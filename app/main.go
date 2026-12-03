// Command acron-app is the app of acron on Wails v3: a narrow window with
// the summary page of the dashboard, to keep beside other windows, the jobs
// to see to in the menu bar, and the events of the daemon as notifications
// that open their job. It does not run the daemon: the daemon runs as a
// service of the OS (acron install), and the app talks to it over its
// socket, as the CLI does, with no token or session.
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/ikawaha/acron/internal/config"
)

// toApp is where the JS of the page sends the app messages: the handler of
// WebKit on macOS, WebView2 on Windows.
const toApp = `(window.webkit?.messageHandlers?.external ?? window.chrome?.webview)`

// pageJS runs in each page of the window: it tells Wails the page is up,
// and gives the page window.acronApp, with which the summary page opens the
// dashboard in the browser (openBrowser of app.js) and the page shown when
// the daemon is down starts it, and copy, with which the page puts text on
// the clipboard (copyText of app.js): WebKit does not let the page do it
// itself on every version.
const pageJS = toApp + `?.postMessage("wails:runtime:ready");
window.acronApp = {
  open: hash => ` + toApp + `.postMessage("acron:open:" + hash),
  start: () => ` + toApp + `.postMessage("acron:start"),
  copy: text => ` + toApp + `.postMessage("acron:copy:" + text),
};`

// pollEvery is how often the app reads the status and the events.
const pollEvery = 5 * time.Second

// app holds the window, the item in the menu bar and the notifications.
type app struct {
	wails  *application.App
	daemon *daemon
	notes  *notifications.NotificationService
	set    *settings
	texts  texts

	mu       sync.Mutex
	win      *application.WebviewWindow
	tray     *application.SystemTray
	onTop    *application.MenuItem
	atLogin  *application.MenuItem
	notify   bool  // the notifications are allowed
	lastID   int64 // the last event told of; -1 until the first read
	quitting bool
}

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	a := &app{daemon: newDaemon(cfg), notes: notifications.New(), set: loadSettings(), texts: textsFor(systemLang()), lastID: -1}
	// The words follow the language of the daemon, when it answers now.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if st, err := a.daemon.status(ctx); err == nil && st.Lang != "" {
		a.texts = textsFor(st.Lang)
	}
	cancel()
	a.wails = application.New(application.Options{
		Name:        "acron",
		Description: "persistent cron jobs for AI agents",
		Services:    []application.Service{application.NewService(a.notes)},
		Assets:      application.AssetOptions{Handler: a.daemon.proxy(http.HandlerFunc(a.downPage))},
		Mac: application.MacOptions{
			// A window beside the others and an item in the menu bar: no icon in the Dock.
			ActivationPolicy: application.ActivationPolicyAccessory,
		},
		RawMessageHandler: a.onMessage,
		ShouldQuit:        func() bool { a.saveFrame(); return true },
	})
	a.openWindow()
	a.makeTray()
	a.notes.OnNotificationResponse(a.onNotification)
	a.wails.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go a.showAtLogin()
		go a.allowNotifications()
		go a.poll()
	})
	if err := a.wails.Run(); err != nil {
		log.Fatal(err)
	}
}

// openWindow opens the window of the summary page, where it was left.
func (a *app) openWindow() {
	w, h := a.set.Width, a.set.Height
	if w <= 0 || h <= 0 {
		w, h = 420, 900
	}
	win := a.wails.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:       "acron",
		Width:       w,
		Height:      h,
		MinWidth:    320,
		MinHeight:   400,
		URL:         "/#compact",
		JS:          pageJS,
		AlwaysOnTop: a.set.OnTop,
		Mac:         application.MacWindow{TitleBar: application.MacTitleBar{HideTitle: true}},
	})
	if a.set.Width > 0 {
		win.SetPosition(a.set.X, a.set.Y)
	}
	// Closing the window hides it: the app stays in the menu bar.
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		a.mu.Lock()
		quitting := a.quitting
		a.mu.Unlock()
		if !quitting {
			e.Cancel()
			a.saveFrame()
			win.Hide()
		}
	})
	a.win = win
}

// show brings the window of the summary page to the front.
func (a *app) show() {
	a.win.Show()
	a.win.Focus()
}

// makeTray puts the item of the app in the menu bar, with its menu.
func (a *app) makeTray() {
	m := a.wails.NewMenu()
	m.Add(a.texts.openSummary).OnClick(func(*application.Context) { a.show() })
	m.Add(a.texts.openDashboard).OnClick(func(*application.Context) { go a.openDashboard("#jobs") })
	m.AddSeparator()
	a.onTop = m.AddCheckbox(a.texts.onTop, a.set.OnTop)
	a.onTop.OnClick(func(*application.Context) {
		on := a.onTop.Checked()
		a.win.SetAlwaysOnTop(on)
		a.set.OnTop = on
		a.saveFrame()
	})
	a.atLogin = m.AddCheckbox(a.texts.atLogin, false)
	a.atLogin.OnClick(func(*application.Context) { go a.setAtLogin(a.atLogin.Checked()) })
	m.AddSeparator()
	m.Add(a.texts.quit).OnClick(func(*application.Context) {
		a.mu.Lock()
		a.quitting = true
		a.mu.Unlock()
		a.wails.Quit()
	})
	a.tray = a.wails.SystemTray.New()
	a.tray.SetTemplateIcon(trayIcon())
	a.tray.SetTooltip("acron")
	a.tray.SetMenu(m)
}

// showAtLogin checks the item of the menu when the app starts at login.
func (a *app) showAtLogin() {
	on, err := a.wails.Autostart.IsEnabled()
	if err != nil {
		log.Printf("start at login: %v", err)
		return
	}
	a.atLogin.SetChecked(on)
}

// setAtLogin makes the app start at the login of the user, or not, and
// shows what became of it.
func (a *app) setAtLogin(on bool) {
	var err error
	if on {
		err = a.wails.Autostart.Enable()
	} else {
		err = a.wails.Autostart.Disable()
	}
	if err != nil {
		log.Printf("start at login: %v", err)
	}
	a.showAtLogin()
}

// poll reads the status for the menu bar and the events for the
// notifications, every pollEvery.
func (a *app) poll() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), pollEvery)
		a.pollOnce(ctx)
		cancel()
		time.Sleep(pollEvery)
	}
}

func (a *app) pollOnce(ctx context.Context) {
	st, err := a.daemon.status(ctx)
	if err != nil {
		a.tray.SetLabel("!")
		a.tray.SetTooltip(a.texts.down)
		return
	}
	label, tip := trayText(st, a.texts)
	a.tray.SetLabel(label)
	a.tray.SetTooltip(tip)

	a.mu.Lock()
	after, notify := a.lastID, a.notify
	a.mu.Unlock()
	evs, last, err := a.daemon.events(ctx, after)
	if err != nil {
		return
	}
	a.mu.Lock()
	a.lastID = last
	a.mu.Unlock()
	if !notify {
		return
	}
	for _, e := range evs {
		if !notifies(e) {
			continue
		}
		if err := a.notes.SendNotification(notificationOf(e)); err != nil {
			log.Printf("notify: %v", err)
		}
	}
}

// trayText is the label of the item in the menu bar, the number of jobs to
// see to (nothing for none, ! when the scheduler is stuck), and its tooltip.
func trayText(st status, tx texts) (string, string) {
	if st.Stalled {
		return "!", tx.stalled
	}
	if n := st.Attention(); n > 0 {
		return fmt.Sprint(n), fmt.Sprintf(tx.attention, st.Failing, st.Blocked)
	}
	return "", tx.allWell
}

// notifies tells whether an event is shown as a notification: not the
// missed times of the jobs (the machine slept), which a laptop has every
// morning; the dashboard and the summary tell of them.
func notifies(e event) bool { return e.Kind != "missed" }

// notificationOf is the notification of an event: the job and the text of
// the daemon, which opens the job when clicked.
func notificationOf(e event) notifications.NotificationOptions {
	return notifications.NotificationOptions{
		ID:       fmt.Sprintf("acron-event-%d", e.ID),
		Title:    e.Job,
		Body:     e.Text,
		ThreadID: "acron",
		Data:     map[string]any{"job": e.Job},
	}
}

// allowNotifications asks the system for the notifications, once. Without a
// bundle (go run, a plain binary) there are none.
func (a *app) allowNotifications() {
	ok, err := a.notes.RequestNotificationAuthorization()
	if err != nil {
		log.Printf("notifications: %v", err)
		return
	}
	a.mu.Lock()
	a.notify = ok
	a.mu.Unlock()
}

// onNotification opens the job of a notification clicked, in the window.
func (a *app) onNotification(r notifications.NotificationResult) {
	if r.Error != nil {
		return
	}
	job, _ := r.Response.UserInfo["job"].(string)
	a.win.SetURL(jobPage(job))
	a.show()
}

// jobPage is the page of the window for job: its detail, or the summary
// page for no job (or a name that is not one).
func jobPage(job string) string {
	if job == "" || !validHash("#jobs/"+job) {
		return "/#compact"
	}
	return "/#job/" + url.PathEscape(job)
}

// openDashboard opens the dashboard at hash in the browser, logged in.
func (a *app) openDashboard(hash string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, err := a.daemon.loginURL(ctx, hash)
	if err != nil {
		log.Printf("open the dashboard: %v", err)
		return
	}
	if err := a.wails.Browser.OpenURL(u); err != nil {
		log.Printf("open the dashboard: %v", err)
	}
}

// onMessage takes the messages of the page: acron:open:<hash> to open the
// dashboard there in the browser (loginURL takes only its pages),
// acron:start to start the daemon, and acron:copy:<text> to put the text on
// the clipboard. Only the pages of the window send them;
// the pages come from the daemon or from the app.
func (a *app) onMessage(from application.Window, message string, _ *application.OriginInfo) {
	if a.win == nil || from.ID() != a.win.ID() {
		return
	}
	switch {
	case strings.HasPrefix(message, "acron:open:"):
		go a.openDashboard(strings.TrimPrefix(message, "acron:open:"))
	case message == "acron:start":
		go a.startDaemon()
	case strings.HasPrefix(message, "acron:copy:"):
		go a.wails.Clipboard.SetText(strings.TrimPrefix(message, "acron:copy:"))
	}
}

// startDaemon runs `acron start`, and shows the page again.
func (a *app) startDaemon() {
	bin := acronBinary()
	if bin == "" {
		log.Print("start the daemon: no acron in PATH or in the Go bin directory")
		return
	}
	if out, err := exec.Command(bin, "start").CombinedOutput(); err != nil {
		log.Printf("acron start: %v: %s", err, out)
	}
	time.Sleep(2 * time.Second)
	a.win.SetURL("/#compact")
}

// acronBinary finds the acron CLI: an app opened from the Finder has little
// of the PATH of the shell.
func acronBinary() string {
	if p, err := exec.LookPath("acron"); err == nil {
		return p
	}
	var dirs []string
	if d := os.Getenv("GOBIN"); d != "" {
		dirs = append(dirs, d)
	}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "go", "bin"))
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	for _, d := range dirs {
		if p := filepath.Join(d, "acron"); fileExists(p) {
			return p
		}
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// downPage is the page of the window while the daemon does not answer: it
// tries again by itself, and offers to start the daemon.
func (a *app) downPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="5">
<style>body{font:14px -apple-system,"Hiragino Sans",sans-serif;padding:24px;color:#1d1d1b;background:#f7f7f5}
@media (prefers-color-scheme: dark){body{color:#ecece8;background:#161615}}button{font-size:13px;padding:4px 12px}</style>
</head><body><h1 style="font-size:16px">acron</h1><p>%s</p><p><button onclick="window.acronApp&&window.acronApp.start()">acron start</button></p>
<p style="font-size:12px;opacity:.7">%s</p></body></html>`, a.texts.downBody, a.texts.downRetry)
}

// saveFrame keeps where the window is and how big, for the next start.
func (a *app) saveFrame() {
	if a.win == nil {
		return
	}
	a.set.X, a.set.Y = a.win.Position()
	a.set.Width, a.set.Height = a.win.Size()
	if err := a.set.save(); err != nil {
		log.Printf("save the settings: %v", err)
	}
}

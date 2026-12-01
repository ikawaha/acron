# The app (macOS)

This is an app of acron to keep beside your other windows and look at (`app/`, Wails v3). It shows the "summary" page of the dashboard in a narrow window, shows the number of jobs to see to in the menu bar, and shows the notices of the daemon as notifications of the OS.

```sh
cd app && ./build.sh          # build/acron.app (the signature works only on this Mac. If app/icon.png exists, it becomes the icon)
open build/acron.app
```

- The daemon is not inside. Run it as a service of the OS with `acron install && acron start` as before, and the app talks to it over the socket (the same as the CLI. No token or login is needed). The jobs keep running when you close the app
- Window: the summary page (from 420×900. It remembers the position and the size). When you close it, it hides, and you can open it again from the menu bar. You can switch to the page of a job or the list of a state inside the window, so you can see and operate with the app alone. The wide dashboard opens in the browser from the icon at the top right of the window or "Open the dashboard" in the menu (the app does the login)
- Menu bar: the number of failing jobs and runs that cannot start (only a clock if there are none, `!` if the scheduler is stopped, `!` if it cannot reach the daemon). The menu has "Open the summary", "Open the dashboard", "Keep on top", "Start at login" and "Quit acron". It does not show in the Dock. "Start at login" registers the app as a login item of macOS (from the next login)
- Notifications: the app shows the events that happen while it runs (failures, recovery, runs that cannot start, runs that do not end, files that cannot be used) as notifications, and when you click one, it brings the window to the front and opens the page of that job. Allow notifications when you first start it. They double the notifications of the OS from the daemon, so if you use the app, set `notify.os: false` in `config.yaml` to stop the notifications of the daemon (a notification of the daemon does not open the job when you click it)
- If the daemon is stopped, the window shows an "acron start" button (it tries to connect again every 5 seconds)
- The language follows `lang` of the daemon. The settings are in `~/Library/Application Support/acron/app.json`
- There are no builds for Windows and Linux yet

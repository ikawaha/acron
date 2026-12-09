const $app = document.getElementById("app");
// The language of the dashboard, ja or en: the one chosen in this browser,
// or else the daemon's (lang of /api/status). The texts are written in
// Japanese here; t gives them in English from EN (i18n.js), filling in the
// {names} of v.
let chosenLang = null, uiLang = "ja";
try { chosenLang = localStorage.getItem("acron.lang"); } catch {}
if (chosenLang === "ja" || chosenLang === "en") uiLang = chosenLang; else chosenLang = null;
document.documentElement.lang = uiLang;
function t(text, v) {
  const out = uiLang === "en" && Object.hasOwn(EN, text) ? EN[text] : text;
  return v ? out.replace(/\{(\w+)\}/g, (m, k) => Object.hasOwn(v, k) ? String(v[k]) : m) : out;
}
// translated gives the strings of a map in the language of the dashboard.
const translated = o => new Proxy(o, { get: (x, k) => typeof x[k] === "string" ? t(x[k]) : x[k] });
const locale = () => uiLang === "en" ? "en-US" : "ja-JP";
// paren puts x in parentheses of the language: （x） or " (x)".
const paren = x => uiLang === "en" ? ` (${x})` : `（${x}）`;
// setLang switches the language, from the daemon's or the one chosen.
function setLang(l) {
  if (l !== "ja" && l !== "en") return;
  uiLang = l;
  document.documentElement.lang = l;
}
let jobs = [], selected = null, detail = null, logRun = null, logText = null, logInput = null, lastError = null, detailItems = null;
// The latest operations on the selected job (the audit), newest first.
let detailAudit = [];
// Who looks at the dashboard (/whoami): a person the load balancer logged
// in (kind user), with the role read or write; read hides the operations.
let viewer = null;
let dryResult = null; // { job, res }: the latest dry run
let showNoItems = false; // the runs whose check found nothing, folded by default
// The parts of the detail that fold, the settings of the job and its prompt
// or command: open or not as the viewer chose last (null: open when the list
// and the detail stand side by side).
const opened = { settings: null, body: null };
for (const k of Object.keys(opened)) try { const v = localStorage.getItem(`acron.${k}Open`); if (v === "1" || v === "0") opened[k] = v === "1"; } catch {}
// unfolded: the long contents of the detail opened in full (tools, the
// prompt or command), by job and what.
let unfolded = new Set();
// colWidths: the widths of the columns of the list of jobs as the viewer
// dragged them, in px by column (the last one takes what is left), kept in
// the browser; null: the widths follow the contents. resizing: a border of a
// column is being dragged.
const listCols = ["pick", "state", "name", "schedule", "next", "recent", "last_ok"];
let colWidths = null, resizing = false;
try { const v = JSON.parse(localStorage.getItem("acron.colWidths") || "null"); if (v && typeof v === "object") colWidths = v; } catch {}
const wide = () => window.matchMedia("(min-width: 1100px)").matches;
// The runs of the detail: the filter by status (a key of runFilters, "" for
// all), how many are shown, and how many there are and whether there are more.
let runFilter = "", runsShown = 30, runsTotal = 0, runsMore = false;
const runFilters = { "": { label: "すべて" }, failed: { label: "失敗", status: ["failed", "timeout", "aborted", "denied"] },
  success: { label: "成功", status: ["success"] }, stopped: { label: "中止", status: ["stopped"] },
  skipped: { label: "スキップ", status: ["skipped"] }, no_items: { label: "対象なし", status: ["no_items"] } };
let showDone = false;
// The job being edited: its form is kept while the list refreshes.
let editing = null;
// The groups of jobs, with their slots and the jobs that wait.
let groups = { groups: [], undefined: [] };
// The page shown: the jobs, the overview (#overview), the queue (#queue) or
// the timeline (#timeline);
// the hash of the URL keeps it across reloads. #jobs/<name> opens the jobs
// with that job selected, and #jobs/<name>/<run> with the output of that run.
let view = "jobs", queue = null, upcoming = null, timeline = null;
// The summary page (#compact): a narrow page of one column to keep beside
// other windows (acron ui -compact, the app). What it shows, read together;
// the overview of the dashboard (#overview) shows the same in its own page.
let compact = null;
// The pages one goes to from the summary page, in the same window: #job/<name>
// (the detail of a job, #job/<name>/<run> with the output of a run) and
// #state/<state> (the jobs in a state). cstate is the state, cjobs its jobs.
// navDepth counts the pages gone to from the summary page, to go back.
let cstate = null, cjobs = null, navDepth = 0;
// The span of the timeline before now, in hours, kept in the browser.
let timelineHours = 24;
// When the timeline was last read, and how often it is read again.
let timelineAt = 0;
// The texts over the bars of the timeline, made when the pointer comes on one.
let tlTips = [];
const timelineEvery = () => (timelineHours <= 1 ? 5 : timelineHours <= 3 ? 10 : timelineHours <= 6 ? 15 : timelineHours <= 24 ? 30 : 60) * 1000;
let pointerDown = false;
addEventListener("pointerdown", () => { pointerDown = true; }, true);
addEventListener("pointerup", () => { pointerDown = false; }, true);
addEventListener("pointercancel", () => { pointerDown = false; }, true);
try { timelineHours = Number(localStorage.getItem("acron.timelineHours")) || 24; } catch {}
// Whether the timeline shows the jobs with nothing in its span too, kept in
// the browser; by default it leaves them out.
let timelineAll = false;
try { timelineAll = localStorage.getItem("acron.timelineAll") === "1"; } catch {}
// The jobs of the timeline in the order last drawn, and whether a mouse is
// over it: while it is, the timeline keeps that order, so that a row does
// not move away from under the pointer when a run starts.
let timelineOrder = [], overTimeline = false;
function readHash() {
  let h = location.hash.slice(1);
  try { h = decodeURIComponent(h); } catch {}
  view = h === "queue" || h === "timeline" || h === "compact" || h === "overview" ? h : "jobs";
  if (h.startsWith("job/") && h.length > 4) {
    const [name, run] = h.slice(4).split("/");
    view = "cjob"; selected = name; logRun = Number(run) || null;
  }
  if (h.startsWith("state/")) { view = "cstate"; cstate = h.slice(6); }
  if (view === "compact") navDepth = 0;
  if (h.startsWith("jobs/") && h.length > 5) {
    const [name, run] = h.slice(5).split("/");
    selected = name; logRun = Number(run) || null;
    history.replaceState(null, "", "#jobs");
  }
}
// The jobs checked in the list, by name, for an operation on them all; kept
// across pages and refreshes. bulkStop: a pause also stops the running runs
// of interruptible jobs.
let checked = new Set(), bulkStop = false;
// The events not marked seen yet in this browser (failures beginning, going
// on, over; files that cannot be used), and whether their list is open. The
// daemon keeps nothing of what was seen: the browser keeps the last ID seen,
// and without one shows the events of the last 24 hours.
let unread = [], unreadLast = 0, showEvents = false, eventsSeen = null;
// The job whose failure is being marked as handled: its form is open, and
// the page is not drawn again by itself meanwhile (the note would be lost).
let ackForm = null;
try { const v = localStorage.getItem("acron.eventsSeen"); if (v !== null && v !== "") eventsSeen = Number(v); } catch {}
// ?job=<name> opens the dashboard with that job selected.
try { const q = new URLSearchParams(location.search).get("job"); if (q) selected = q; } catch {}
// Filters of the list and the grouped view, kept in the browser.
let tagFilter = [], groupFilter = null, stateFilter = null, byGroup = false, tagCounts = [];
try {
  tagFilter = JSON.parse(localStorage.getItem("acron.tags") || "[]");
  groupFilter = localStorage.getItem("acron.group") || null;
  stateFilter = localStorage.getItem("acron.state") || null;
  byGroup = localStorage.getItem("acron.byGroup") === "1";
} catch {}
// The sections of the grouped view that are folded, by group ("" for the
// jobs without groups), kept in the browser.
let folded = new Set();
try { folded = new Set(JSON.parse(localStorage.getItem("acron.folded") || "[]")); } catch {}
// After the filters, which #state/<state> sets.
readHash();
function saveFolded() {
  try { localStorage.setItem("acron.folded", JSON.stringify([...folded])); } catch {}
}
function saveFilters() {
  try {
    localStorage.setItem("acron.tags", JSON.stringify(tagFilter));
    groupFilter ? localStorage.setItem("acron.group", groupFilter) : localStorage.removeItem("acron.group");
    stateFilter ? localStorage.setItem("acron.state", stateFilter) : localStorage.removeItem("acron.state");
    localStorage.setItem("acron.byGroup", byGroup ? "1" : "0");
  } catch {}
}
// In the grouped view, the list is not paged: it shows all jobs, up to this many.
const groupedLimit = 500;
// The server sorts and pages the list; the dashboard only asks.
const pageSize = 50;
let sort = { key: "state", desc: null }, page = 0, total = 0, counts = {}, fileErrors = [];
// The things about the daemon to see to, from /api/status.
let daemonWarnings = [];
// The runs that wait in the queue, those that cannot start too, and the
// ones that cannot start until their job or group is changed, from /api/status.
let queuedRuns = 0, blockedRuns = [];
try {
  showDone = localStorage.getItem("acron.showDone") === "1";
  sort = { ...sort, ...JSON.parse(localStorage.getItem("acron.sort") || "{}") };
} catch {}
// The natural order of each key, as the server sorts without order.
const naturalDesc = { state: false, name: false, next_run: false, last_run: true };

// The time zone of acron, from /api/status: times are told in it, not in the
// browser's. Undefined (the browser's) until it is known, or when acron uses
// the local time of its system with no name.
let tz;
// How many runs each job keeps unless it says otherwise, from /api/status.
let defaultHistory = 100;
let defaultHistoryDays = 7;
// The runs a job may ask to be told of besides its failures (notify_on).
const notifyOnLabel = { started: "始まったとき", finished: "終わったとき" };
// wall is the date and time of d in the time zone z as YYYY-MM-DDTHH:MM.
// dtf keeps the date formats: making one takes a tenth of a millisecond, and
// the timeline formats thousands of times.
const dtfs = new Map();
const dtf = (loc, opts) => {
  const k = loc + JSON.stringify(opts);
  let f = dtfs.get(k);
  if (!f) dtfs.set(k, f = new Intl.DateTimeFormat(loc, opts));
  return f;
};
const wall = (d, z) => dtf("sv-SE", { timeZone: z, year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d).replace(" ", "T");
const fmtTime = s => {
  if (!s) return "—";
  const d = new Date(s);
  const sameDay = wall(d, tz).slice(0, 10) === wall(new Date(), tz).slice(0, 10);
  const hm = dtf(locale(), { timeZone: tz, hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d);
  return sameDay ? hm : dtf(locale(), { timeZone: tz, month: "numeric", day: "numeric" }).format(d) + " " + hm;
};
const rel = s => {
  if (!s) return "";
  const diff = (new Date(s) - new Date()) / 1000, a = Math.abs(diff);
  if (uiLang === "en") {
    const v = a < 60 ? `${Math.round(a)}s` : a < 3600 ? `${Math.round(a / 60)}m` : a < 86400 ? `${Math.round(a / 3600)}h` : `${Math.round(a / 86400)}d`;
    return diff >= 0 ? `in ${v}` : `${v} ago`;
  }
  const v = a < 60 ? `${Math.round(a)}秒` : a < 3600 ? `${Math.round(a / 60)}分` : a < 86400 ? `${Math.round(a / 3600)}時間` : `${Math.round(a / 86400)}日`;
  return diff >= 0 ? `${v}後` : `${v}前`;
};
const dur = s => s < 60 ? `${s}s` : s < 3600 ? `${Math.floor(s / 60)}m${s % 60}s` : `${Math.floor(s / 3600)}h${Math.floor(s % 3600 / 60)}m`;
// runningNote compares a running run with how long the runs of its job
// usually take (du of the detail): about how long it has left, or that it
// takes longer than usual.
const runningNote = (r, du) => {
  if (!du || r.status !== "running") return "";
  const took = r.duration_sec;
  // A tentative p90 is about the longest run: past it is not "longer than usual" yet.
  // Past twice the p90, and 5 minutes past it, the daemon tells of it as slow.
  if (!du.tentative && took > Math.max(2 * du.p90_seconds, du.p90_seconds + 300)) return `<div class="desc error" title="${t("10 回に 9 回は {d} 以内に終わっています。お知らせ（slow）も出しました", { d: dur(du.p90_seconds) })}">${t("ずっと長い（止まっているかもしれません）")}</div>`;
  if (took > du.p90_seconds && !du.tentative) return `<div class="desc error" title="${t("10 回に 9 回は {d} 以内に終わっています", { d: dur(du.p90_seconds) })}">${t("ふだんより長い")}</div>`;
  if (took < du.median_seconds) return `<div class="desc">${t("あと {d} ほど", { d: dur(du.median_seconds - took) })}</div>`;
  return `<div class="desc">${t("ふだん {d}", { d: dur(du.median_seconds) })}</div>`;
};
const firstLine = s => String(s ?? "").trim().split("\n")[0];
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const stateLabel = translated({ running: "実行中", queued: "待機中", paused: "一時停止中", failing: "失敗", blocked: "起動不可", overdue: "遅延", stopped: "中止", ok: "正常", idle: "未実行", done: "完了" });
// What each state means, shown when the pointer is on it.
const stateDesc = translated({
  running: "いま動いている実行がある",
  queued: "実行がグループの slot や停止時間帯の終わりなどを待っている",
  paused: "一時停止中で、スケジュールでは動かない（今すぐ実行はできる）",
  failing: "最後の実行が失敗した（失敗・タイムアウト・拒否。デーモンの停止による中断は、時刻を過ぎた 1 回だけのジョブのときだけ）",
  blocked: "実行が待っているが、ジョブかグループを直すまで起動しない（グループが定義されていない、slot が足りない）",
  overdue: "期限内に実行する（within）ジョブが、期限までに成功していない",
  stopped: "最後の実行を意図して止めた（取り消し、一時停止で止めた）。失敗には数えない",
  ok: "最後の実行が成功した",
  idle: "まだ一度も実行していない",
  done: "1 回だけのジョブが成功して終わった",
});
// A job with a once schedule whose time has passed cannot be resumed until it gets a new time.
const isOnce = j => j.schedule.type === "once";
const oncePassed = j => isOnce(j) && j.schedule.at[0] <= wall(new Date(), j.schedule.timezone || tz);
// The schedule as its type and fields, as a job file writes them.
const scheduleFields = s => [
  `type: ${s.type}`,
  s.interval && `interval: ${s.interval}`,
  s.days && `days: [${s.days.join(", ")}]`,
  s.day && `day: ${s.day}`,
  s.at && `at: [${s.at.join(", ")}]`,
  s.expr && `expr: "${s.expr}"`,
  s.timezone && `timezone: ${s.timezone}`,
  s.within && `within: ${s.within}`,
  s.min_interval && `min_interval: ${s.min_interval}`,
  s.anchor && `anchor: ${s.anchor}`,
  s.retry_after && `retry_after: ${s.retry_after}`,
].filter(Boolean).join(", ");
const statusLabel = translated({ queued: "待機中", pending: "開始待ち", running: "実行中", success: "成功", failed: "失敗", timeout: "タイムアウト", skipped: "スキップ", aborted: "中断", stopped: "中止", denied: "拒否", no_items: "対象なし" });
const errorKindLabel = translated({ transient: "一時的", permanent: "恒久的", config: "設定の問題" });
const triggerLabel = translated({ schedule: "定期", catchup: "振替", manual: "手動", retry: "再試行", rerun: "やり直し" });

async function api(path, opts = {}) {
  const res = await fetch(path, { ...opts, headers: { "X-Acron-Request": "1", "Content-Type": "application/json", ...(opts.headers || {}) } });
  if (res.status === 401) throw Object.assign(new Error("unauthorized"), { unauthorized: true });
  if (!res.ok) {
    let msg = res.statusText;
    try { const b = await res.json(); msg = b.message || msg; } catch {}
    throw Object.assign(new Error(msg), { status: res.status });
  }
  return res.status === 204 ? null : res.json();
}

// listQuery is the query of the list as filtered and sorted now.
function listQuery(limit, offset) {
  const q = new URLSearchParams({ sort: sort.key, limit, offset });
  tagFilter.forEach(t => q.append("tag", t));
  if (groupFilter) q.set("group", groupFilter);
  if (sort.desc !== null) q.set("order", sort.desc ? "desc" : "asc");
  if (stateFilter) q.set("state", stateFilter);
  else if (!showDone) ["failing", "blocked", "overdue", "stopped", "running", "queued", "ok", "idle", "paused"].forEach(st => q.append("state", st));
  return q;
}

// queueQuery is the query of the queue as filtered now: the tags and the
// group are those of the list.
function queueQuery() {
  const q = new URLSearchParams();
  tagFilter.forEach(t => q.append("tag", t));
  if (groupFilter) q.set("group", groupFilter);
  return q;
}

// upcomingLimit is how many jobs the queue page shows with their next run.
const upcomingLimit = 10;

// upcomingQuery is the query of the jobs that run next, nearest first, as
// the queue is filtered now. The jobs without a next run (paused, done) come
// last, and are left out.
function upcomingQuery() {
  const q = queueQuery();
  q.set("sort", "next_run");
  q.set("limit", upcomingLimit);
  return q;
}

// pickAllMatching checks every job that matches the filters, on all pages.
async function pickAllMatching() {
  try {
    for (let offset = 0; ; offset += 500) {
      const res = await api(`/api/jobs?${listQuery(500, offset)}`);
      res.jobs.forEach(j => checked.add(j.name));
      if (offset + res.jobs.length >= res.total || !res.jobs.length) break;
    }
  } catch (e) { alert(e.message); }
  render();
}

const bulkLabel = translated({ paused: "一時停止", resumed: "再開", unchanged: "変化なし", failed: "失敗" });

// bulkAct pauses or resumes the checked jobs, after a confirmation, and tells
// what became of each.
async function bulkAct(action) {
  const names = [...checked].sort();
  if (!names.length) return;
  const stop = action === "pause" && bulkStop;
  const head = (action === "pause" ? t("{n} 件のジョブを一時停止します", { n: names.length }) : t("{n} 件のジョブを再開します", { n: names.length }))
    + (stop ? t("（interruptible のジョブは、実行中のものも止めます）") : "") + t("。");
  const list = names.slice(0, 20).join("\n") + (names.length > 20 ? "\n" + t("ほか {n} 件", { n: names.length - 20 }) : "");
  if (!confirm(`${head}\n\n${list}`)) return;
  try {
    const res = await api(`/api/jobs/${action}`, { method: "POST", body: JSON.stringify({ names, stop_running: stop }) });
    const n = {};
    res.jobs.forEach(it => n[it.result] = (n[it.result] || 0) + 1);
    const lines = [Object.entries(n).map(([k, v]) => t("{label} {n} 件", { label: bulkLabel[k], n: v })).join(t("、"))];
    const failed = res.jobs.filter(it => it.result === "failed");
    if (failed.length) lines.push("", t("失敗:"), ...failed.map(it => `${it.name}: ${it.error}`));
    const stopped = res.jobs.filter(it => it.run === "stopped"), going = res.jobs.filter(it => it.run === "running");
    if (stopped.length) lines.push("", t("実行中のものを止めました: {names}", { names: stopped.map(it => it.name).join(", ") }));
    if (going.length) lines.push("", t("実行中のものは最後まで動きます: {names}", { names: going.map(it => it.name).join(", ") }));
    checked = new Set(failed.map(it => it.name));
    alert(lines.join("\n"));
  } catch (e) { alert(e.message); }
  await refresh();
}

async function refresh({ auto = false } = {}) {
  // Rendering would replace the form being filled in, or the bar dragged.
  if (editing || resizing || (auto && ackForm)) return;
  try {
    // The socket of the app does not tell (it can do all).
    if (!viewer) viewer = await api("/whoami").catch(() => ({}));
    // The header and the events are on every page; each page reads what it shows.
    const common = Promise.all([api("/api/status"), api(`/api/events?${eventsSeen !== null ? `after=${eventsSeen}` : "since=24h"}&limit=100`)]);
    if (view === "cjob" || view === "cstate") {
      if (view === "cjob" && !selected) { location.hash = "#compact"; return; }
      const [list, [st, ev]] = await Promise.all([
        view === "cstate" ? api(`/api/jobs?state=${encodeURIComponent(cstate)}&limit=200`) : null, common]);
      if (view === "cjob") {
        try { await loadDetail(false); }
        catch (e) { if (e.status === 404) { selected = null; detail = null; location.hash = "#compact"; return; } throw e; }
      } else { cjobs = list.jobs; counts = list.counts; }
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history; defaultHistoryDays = st.history_days ?? defaultHistoryDays;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
      if (!chosenLang) setLang(st.lang);
      lastError = null;
      return render();
    }
    if (view === "compact" || view === "overview") {
      const live = ["ok", "idle", "failing", "overdue", "stopped", "queued", "running"].map(st => `state=${st}`).join("&");
      const [att, next, qu, recent, [st, ev]] = await Promise.all([
        api("/api/jobs?state=failing&state=blocked&state=overdue&acknowledged=false&limit=50"),
        api(`/api/jobs?sort=next_run&limit=8&${live}`),
        api("/api/queue"), api("/api/events?since=24h&limit=20"), common]);
      // How long the running runs usually take, from the detail of their jobs.
      const running = await Promise.all(qu.running.map(r => api(`/api/jobs/${encodeURIComponent(r.job)}?runs=5`)
        .then(d => ({ ...r, du: d.job.usual_duration, run: (d.runs || []).find(x => x.id === r.run_id) })).catch(() => r)));
      compact = { attention: att.jobs, next: next.jobs.filter(j => j.next_run_at), queue: qu, running, recent: recent.events.slice().reverse() };
      counts = att.counts; fileErrors = att.file_errors || [];
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history; defaultHistoryDays = st.history_days ?? defaultHistoryDays;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
      if (!chosenLang) setLang(st.lang);
      lastError = null;
      return render();
    }
    if (view === "timeline") {
      // A day or a week of runs is much to read and draw: read it less often,
      // not while the page is hidden, and not while a button is pressed.
      if (auto && timeline && (document.hidden || pointerDown || Date.now() - timelineAt < timelineEvery())) return;
      timelineAt = Date.now();
      const [tl, res, [st, ev]] = await Promise.all([api(`/api/timeline?hours=${timelineHours}`), api(`/api/jobs?${listQuery(1, 0)}`), common]);
      timeline = tl;
      counts = res.counts; fileErrors = res.file_errors || []; tagCounts = res.tags || [];
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history; defaultHistoryDays = st.history_days ?? defaultHistoryDays;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
      if (!chosenLang) setLang(st.lang);
      lastError = null;
      return render();
    }
    if (view === "queue") {
      const [qu, res, next, [st, ev]] = await Promise.all([api(`/api/queue?${queueQuery()}`), api(`/api/jobs?${listQuery(1, 0)}`),
        api(`/api/jobs?${upcomingQuery()}`), common]);
      queue = qu; groups = { groups: qu.groups, undefined: qu.undefined };
      upcoming = next.jobs.filter(j => j.next_run_at);
      counts = res.counts; fileErrors = res.file_errors || []; tagCounts = res.tags || [];
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history; defaultHistoryDays = st.history_days ?? defaultHistoryDays;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
      if (!chosenLang) setLang(st.lang);
      lastError = null;
      return render();
    }
    const q = byGroup ? listQuery(groupedLimit, 0) : listQuery(pageSize, page * pageSize);
    const [res, gl, [st, ev]] = await Promise.all([api(`/api/jobs?${q}`), api("/api/groups"), common]);
    groups = gl;
    unread = ev.events; unreadLast = ev.last_id;
    tz = st.timezone || undefined;
    daemonWarnings = st.warnings || [];
    queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
    defaultHistory = st.history; defaultHistoryDays = st.history_days ?? defaultHistoryDays;
    if (!chosenLang) setLang(st.lang);
    if (page > 0 && res.jobs.length === 0 && res.total > 0) { page = Math.floor((res.total - 1) / pageSize); return refresh(); }
    jobs = res.jobs; total = res.total; counts = res.counts; fileErrors = res.file_errors || [];
    tagCounts = res.tags || [];
    // A tag no job has any more is no filter.
    const known = new Set(tagCounts.map(t => t.name));
    if (tagFilter.some(t => !known.has(t))) { tagFilter = tagFilter.filter(t => known.has(t)); saveFilters(); return refresh(); }
    if (selected) {
      // The selected job may be on another page: keep it until it is deleted.
      try { await loadDetail(false); }
      catch (e) { if (e.status === 404) { selected = null; detail = null; } else throw e; }
    }
    lastError = null;
  } catch (e) {
    if (e.unauthorized) return renderLogin();
    lastError = e.message;
  }
  render();
}

// loadRuns reads the runs shown in the detail, runsShown of them in pages
// of at most 100, newest first, as filtered.
async function loadRuns() {
  const base = `/api/jobs/${encodeURIComponent(selected)}/runs?`;
  const runs = [];
  let before = null, more = false, total = 0;
  while (runs.length < runsShown) {
    const q = new URLSearchParams({ limit: Math.min(100, runsShown - runs.length) });
    (runFilters[runFilter]?.status || []).forEach(st => q.append("status", st));
    if (before !== null) q.set("before", before);
    const page = await api(base + q);
    runs.push(...page.runs); total = page.total;
    more = page.next_before != null; before = page.next_before;
    if (!more) break;
  }
  runsTotal = total; runsMore = more;
  return runs;
}

async function loadDetail(resetLog) {
  detail = await api(`/api/jobs/${encodeURIComponent(selected)}?runs=1`);
  detail.runs = await loadRuns();
  detailItems = detail.job.check ? (await api(`/api/jobs/${encodeURIComponent(selected)}/items`).catch(() => ({ items: [] }))).items : null;
  detailAudit = (await api(`/audit?target=${encodeURIComponent("job:" + selected)}&limit=10`).catch(() => ({ entries: [] }))).entries || [];
  if (resetLog || logRun === null) logRun = detail.runs[0]?.id ?? null;
  if (logRun !== null) {
    try {
      const l = await api(`/api/jobs/${encodeURIComponent(selected)}/log?run=${logRun}&tail=65536`);
      logText = (l.truncated ? t("…(先頭を省略)") + "\n" : "") + (l.output || t("(出力なし)"));
      logInput = l.input || null;
    } catch (e) { logText = t("ログを読めませんでした: ") + e.message; logInput = null; }
  } else { logText = null; logInput = null; }
}

async function select(name) {
  if (editing && !confirm(t("編集中の内容を破棄します。"))) return;
  editing = null;
  selected = name; logRun = null; runFilter = ""; runsShown = 30;
  await loadDetail(true); render();
  // On a narrow screen the detail comes below the list.
  if (matchMedia("(max-width: 1099px)").matches) document.querySelector(".detail")?.scrollIntoView({ behavior: "smooth" });
}
// closeDetail closes the detail of the job, which leaves the list the whole
// width.
function closeDetail() {
  if (editing && !confirm(t("編集中の内容を破棄します。"))) return;
  editing = null; selected = null; detail = null; logRun = null; dryResult = null;
  render();
}
async function showLog(id) { logRun = id; await loadDetail(false); render(); }

async function act(action) {
  if (action === "edit") return startEdit();
  if (action === "dry-run") {
    try {
      dryResult = { job: selected, res: await api(`/api/jobs/${encodeURIComponent(selected)}/dry-run`, { method: "POST" }) };
    } catch (e) { alert(e.message); }
    return render();
  }
  if (action === "dry-close") { dryResult = null; return render(); }
  if (action === "ack") return openAck(selected);
  const n = encodeURIComponent(selected);
  try {
    if (action === "unack") {
      await api(`/api/jobs/${n}/acknowledge`, { method: "DELETE" });
    } else if (action === "delete") {
      if (!confirm(t("ジョブ「{name}」を削除します。実行履歴とログも消えます。", { name: selected }))) return;
      await api(`/api/jobs/${n}`, { method: "DELETE" });
      selected = null; detail = null;
    } else if (action === "pause-stop") {
      if (!confirm(t("一時停止して、実行中のものも止めます（SIGTERM のあと、猶予を過ぎたら SIGKILL）。"))) return;
      await api(`/api/jobs/${n}/pause?stop_running=true`, { method: "POST" });
    } else if (action === "force") {
      if (!confirm(t("グループの空きを待たずに、今すぐ起動します。グループの上限を超えることがあります。"))) return;
      await api(`/api/jobs/${n}/run?force=true`, { method: "POST" });
      logRun = null;
    } else {
      const r = await api(`/api/jobs/${n}/${action}`, { method: "POST" });
      if (action === "run") logRun = null;
      if (action === "run" && r?.status === "queued") alert(t("待ち行列で待っています。待っている理由は詳細の「待機中」に出ます。"));
    }
  } catch (e) { alert(e.message); }
  await refresh();
}

// bindColumns lets the borders of the columns of the list of jobs be
// dragged. The first drag fixes the widths of all the columns as they are;
// a double click on a border lets the contents decide them again.
function bindColumns(table) {
  const cols = Object.fromEntries([...table.querySelectorAll("col[data-col]")].map(c => [c.dataset.col, c]));
  const fix = () => {
    table.querySelectorAll("thead th[data-col]").forEach(th => cols[th.dataset.col].style.width = th.getBoundingClientRect().width + "px");
    colWidths = Object.fromEntries(Object.entries(cols).filter(([k]) => k !== "last_ok").map(([k, c]) => [k, Math.round(parseFloat(c.style.width) || 0)]));
    cols.last_ok.style.width = "";
    table.classList.add("fixed");
    fit();
  };
  const fit = () => table.style.width = `max(100%, ${Object.values(colWidths).reduce((a, b) => a + b, 0) + 100}px)`;
  table.querySelectorAll("[data-grip]").forEach(g => {
    g.onclick = e => e.stopPropagation();
    g.onpointerdown = e => {
      e.preventDefault(); e.stopPropagation();
      if (!table.classList.contains("fixed") || !colWidths) fix();
      const k = g.dataset.grip, x0 = e.clientX, w0 = colWidths[k];
      g.setPointerCapture(e.pointerId);
      resizing = true;
      g.onpointermove = m => {
        colWidths[k] = Math.round(Math.max(48, w0 + m.clientX - x0));
        cols[k].style.width = colWidths[k] + "px";
        fit();
      };
      g.onpointerup = g.onpointercancel = () => {
        g.onpointermove = g.onpointerup = g.onpointercancel = null;
        resizing = false;
        try { localStorage.setItem("acron.colWidths", JSON.stringify(colWidths)); } catch {}
      };
    };
    g.ondblclick = e => {
      e.stopPropagation();
      colWidths = null;
      try { localStorage.removeItem("acron.colWidths"); } catch {}
      render();
    };
  });
}

// tagsOf shows the tags of a job, the first max of them when max is given
// and the others as a count.
function tagsOf(j, max) {
  if (!j.tags?.length) return "";
  const shown = max && j.tags.length > max ? j.tags.slice(0, max) : j.tags;
  const more = j.tags.length - shown.length;
  return `<div class="tags">${shown.map(t => `<span class="tag">${esc(t)}</span>`).join("")}${more ? `<span class="tag" title="${esc(j.tags.slice(max).join(", "))}">+${more}</span>` : ""}</div>`;
}

// foldList shows a list of the detail, such as tools: the first few, and a
// button for the others, which shows them all.
function foldList(key, list, empty) {
  if (!list?.length) return esc(empty);
  const open = unfolded.has(key) || list.length <= 6;
  const shown = open ? list : list.slice(0, 5);
  return `${esc(shown.join(", "))}${open ? (list.length > 6 ? ` <button class="link" data-unfold="${esc(key)}">${t("たたむ")}</button>` : "")
    : ` <button class="link" data-unfold="${esc(key)}">${t("ほか {n} 件", { n: list.length - shown.length })}</button>`}`;
}

// foldPre shows a long text (the prompt or the command) by its first lines,
// with a button that shows it all.
function foldPre(key, text) {
  const long = text.split("\n").length > 8 || text.length > 800;
  const open = !long || unfolded.has(key);
  return `<pre class="${open ? "" : "folded"}">${esc(text)}</pre>${long ? `<button class="link" data-unfold="${esc(key)}">${open ? t("たたむ") : t("全部表示（{n} 行）", { n: text.split("\n").length })}</button>` : ""}`;
}

// The states to filter the list by, in the order of sort=state; those in
// alwaysStates are shown with no jobs too.
const filterStates = ["failing", "blocked", "overdue", "stopped", "running", "queued", "ok", "idle", "paused"];
const alwaysStates = new Set(["failing", "running", "ok", "paused"]);

// renderStates shows the number of jobs in each state, as buttons that
// filter the list by the state, and the switch to show the done jobs.
function renderStates() {
  const total = Object.values(counts).reduce((a, b) => a + b, 0);
  const btn = (st, label, n, cls = "") => {
    const on = (stateFilter || "") === st;
    const title = stateDesc[st] ? ` title="${esc(stateDesc[st])}"` : "";
    return `<button class="chip ${cls} ${on ? "on" : ""}" data-state="${st}" aria-pressed="${on}"${title}>${label}<b>${n}</b></button>`;
  };
  return `<div class="filters" role="group" aria-label="${t("状態で絞り込む")}"><span class="filter-label">${t("状態")}</span>
    ${btn("", t("すべて"), showDone ? total : total - (counts.done || 0))}
    ${filterStates.filter(st => alwaysStates.has(st) || counts[st] || stateFilter === st)
      .map(st => btn(st, stateLabel[st], counts[st] || 0, st === "failing" || st === "blocked" ? "bad" : "")).join("")}
    ${counts.done || stateFilter === "done" ? btn("done", stateLabel.done, counts.done || 0) : ""}
    ${counts.done ? `<label class="toggle" ${stateFilter ? `title="${t("状態で絞り込んでいる間は、その状態のジョブだけを表示します。完了したジョブは「完了」で絞り込むか、「すべて」でこれをオンにすると表示します")}"` : ""}><input type="checkbox" id="show-done" ${showDone ? "checked" : ""} ${stateFilter ? "disabled" : ""}>${t("完了 <b>{n}</b> も表示", { n: counts.done })}</label>` : ""}
  </div>`;
}

// renderFilters shows the tags to filter by, the group filtered by, and the
// switch of the grouped view. The queue page shares the tags and the group,
// but has no grouped view.
function renderFilters(onQueue = false) {
  const hasGroups = !onQueue && ((groups.groups || []).length || (groups.undefined || []).length);
  if (!tagCounts.length && !groupFilter && !hasGroups) return "";
  return `<div class="filters">${tagCounts.length || groupFilter ? `<span class="filter-label">${t("タグ")}</span>` : ""}
    ${tagCounts.map(t => `<button class="chip ${tagFilter.includes(t.name) ? "on" : ""}" data-tag="${esc(t.name)}" aria-pressed="${tagFilter.includes(t.name)}">${esc(t.name)}<b>${t.jobs}</b></button>`).join("")}
    ${groupFilter ? `<button class="chip on" id="clear-group" title="${t("グループの絞り込みを外す")}">${t("グループ: {name}", { name: esc(groupFilter) })} ×</button>` : ""}
    ${hasGroups ? `<label class="toggle"><input type="checkbox" id="by-group" ${byGroup ? "checked" : ""}>${t("グループごと")}</label>` : ""}
  </div>`;
}

// groupedRows puts the jobs under each of their groups, in the order of the
// list. A job in two groups is under both; jobs without groups come last.
function groupedRows(list, row) {
  const sections = [];
  const defined = groups.groups || [];
  for (const g of defined) sections.push({ key: g.name, title: `<b>${esc(g.name)}</b> · ${t("使用中の slot {used} / {max}", { used: g.in_use, max: g.max_concurrent })}${g.waiting.length ? ` · <span class="queue-reason">${t("待機中 {n}", { n: g.waiting.length })}</span>` : ""}`, has: j => (j.groups || []).includes(g.name) });
  for (const name of groups.undefined || []) sections.push({ key: name, title: `<b>${esc(name)}</b> · <span class="error">${t("定義されていません")}</span>`, has: j => (j.groups || []).includes(name) });
  sections.push({ key: "", title: `<b>${t("グループなし")}</b>`, has: j => !(j.groups || []).length });
  // A folded section shows only its head, with how many jobs it has and
  // how many of them to see to.
  return sections.map(s => {
    const js = list.filter(s.has);
    if (!js.length) return "";
    const open = !folded.has(s.key);
    const bad = js.filter(toSeeTo).length;
    return `<tr class="section"><td colspan="7"><button class="fold" data-fold="${esc(s.key)}" aria-expanded="${open}" title="${open ? t("折りたたむ") : t("開く")}"><span class="caret">${open ? "▾" : "▸"}</span>${s.title} · ${t("{n} 件", { n: js.length })}${!open && bad ? ` · <span class="error">${t("要対応 {n}", { n: bad })}</span>` : ""}</button></td></tr>${open ? js.map(row).join("") : ""}`;
  }).join("");
}

// groupRules tells the rules of a group in a few words.
function groupRules(g) {
  return [g.queue === "backfill" ? t("追い越しあり（{d} 待てば止める）", { d: g.starve_after }) : t("追い越しなし"),
    g.min_gap && t("起動の間隔 {d}", { d: g.min_gap }), g.cooldown && t("終了後 {d}", { d: g.cooldown }),
    g.blackout?.length && t("起動しない {w}", { w: g.blackout.join(t("、")) }) + (g.timezone ? paren(g.timezone) : "")].filter(Boolean).join(" · ");
}

// What each kind of wait of a queued run is called, and whether it is
// something to fix rather than to wait for.
const waitLabel = translated({ slots: "slot 待ち", min_gap: "間隔待ち", cooldown: "クールダウン", behind: "順番待ち", too_heavy: "slot が足りない",
  undefined: "グループ未定義", blackout: "停止時間帯", retry: "再試行待ち", running: "実行中", lookahead: "先読みで見送り" });
const waitBad = new Set(["too_heavy", "undefined"]);

// elapsed tells how long ago the time s was, such as 12分 or 1時間5分.
function elapsed(s) {
  const sec = Math.max(0, Math.floor((Date.now() - new Date(s)) / 1000));
  if (uiLang === "en") {
    if (sec < 60) return `${sec}s`;
    if (sec < 3600) return `${Math.floor(sec / 60)}m${sec % 60 ? `${sec % 60}s` : ""}`;
    if (sec < 86400) return `${Math.floor(sec / 3600)}h${Math.floor(sec % 3600 / 60)}m`;
    return `${Math.floor(sec / 86400)}d${Math.floor(sec % 86400 / 3600)}h`;
  }
  if (sec < 60) return `${sec}秒`;
  if (sec < 3600) return `${Math.floor(sec / 60)}分${sec % 60 ? `${sec % 60}秒` : ""}`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}時間${Math.floor(sec % 3600 / 60)}分`;
  return `${Math.floor(sec / 86400)}日${Math.floor(sec % 86400 / 3600)}時間`;
}
// remaining tells how long until the time s, or that it passed.
function remaining(s) {
  const sec = Math.floor((new Date(s) - Date.now()) / 1000);
  if (sec <= 0) return t("過ぎました");
  if (uiLang === "en") {
    if (sec < 60) return `${sec}s left`;
    if (sec < 3600) return `${Math.ceil(sec / 60)}m left`;
    return `${Math.floor(sec / 3600)}h${Math.floor(sec % 3600 / 60)}m left`;
  }
  if (sec < 60) return `あと${sec}秒`;
  if (sec < 3600) return `あと${Math.ceil(sec / 60)}分`;
  return `あと${Math.floor(sec / 3600)}時間${Math.floor(sec % 3600 / 60)}分`;
}
// tick updates the times that count every second, without rendering again.
function tick() {
  $app.querySelectorAll("[data-since]").forEach(el => el.textContent = elapsed(el.dataset.since));
  $app.querySelectorAll("[data-until]").forEach(el => {
    el.textContent = remaining(el.dataset.until);
    el.classList.toggle("soon", new Date(el.dataset.until) - Date.now() < 5 * 60 * 1000);
  });
  // A badge that tells no time turns red as its time comes near.
  $app.querySelectorAll("[data-soon]").forEach(el => el.classList.toggle("soon", new Date(el.dataset.soon) - Date.now() < 5 * 60 * 1000));
  $app.querySelectorAll("[data-progress]").forEach(el => {
    const [from, to] = el.dataset.progress.split("|").map(t => new Date(t).getTime());
    el.style.width = `${Math.min(100, Math.max(0, (Date.now() - from) / (to - from) * 100))}%`;
  });
}
setInterval(tick, 1000);

function waitBadge(r) {
  const k = r.wait?.kind;
  if (!k) return `<span class="wait-badge">${t("確認待ち")}</span>`;
  return `<span class="wait-badge ${waitBad.has(k) ? "bad" : ""}" title="${esc(r.reason || "")}">${waitLabel[k] || esc(k)}</span>`;
}

// deadlineText tells what happens to a queued run at its deadline, and when.
function deadlineText(r) {
  if (!r.deadline) return "";
  const at = fmtTime(r.deadline);
  if (r.on_deadline === "overdue") {
    return new Date(r.deadline) <= Date.now() ? t("{at} の期限を過ぎて遅延しています。優先して起動します", { at }) : t("{at} までに起動しないと遅延", { at });
  }
  return t("{at} までに起動しなければスキップ", { at });
}

// queueChip is a queued run in the row of a group: its place, the job, why
// and how long it waits. The kind of its deadline shows in its look: a
// dashed border for a run that becomes overdue, red once it is, and a badge
// for a run that is dropped at it; the times are in its title.
function queueChip(r) {
  const late = r.deadline && new Date(r.deadline) <= Date.now();
  const due = r.on_deadline === "overdue" ? (late ? "overdue" : "due") : "";
  const title = [r.reason || "", r.wait?.until ? t("{at} まで", { at: fmtTime(r.wait.until) }) : "", deadlineText(r),
    r.holds_back ? t("後ろの実行を止めています") : ""].filter(Boolean).join("\n");
  const deadlineBadge = r.on_deadline === "skip" ? `<span class="dl-badge" data-soon="${esc(r.deadline)}">${t("スキップ")}</span>`
    : due === "overdue" ? `<span class="dl-badge soon">${t("遅延")}</span>` : "";
  return `<button class="qchip ${r.holds_back ? "holds" : ""} ${due}" data-qjob="${esc(r.job)}" title="${esc(title)}">
    <span class="qpos">${r.position}</span><span class="qname">${esc(r.job)}</span>
    ${waitBadge(r)}<span class="muted" data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span>${deadlineBadge}
  </button>`;
}

// slotCell is a running run in the slots of a group, as wide as its weight.
function slotCell(r) {
  const prog = r.timeout_at ? `<span class="bar"><i data-progress="${esc(r.started_at)}|${esc(r.timeout_at)}"></i></span>` : "";
  return `<button class="slot used" style="grid-column: span ${r.weight}" data-qjob="${esc(r.job)}"
    title="${esc(r.job)}${r.run_id ? ` #${r.run_id}` : ""} · ${t("{at} から", { at: fmtTime(r.started_at) })}${r.timeout_at ? ` · ${t("タイムアウト {at}", { at: fmtTime(r.timeout_at) })}` : ""}">
    <span class="qname">${esc(r.job)}</span><span class="muted" data-since="${esc(r.started_at)}">${elapsed(r.started_at)}</span>${prog}</button>`;
}

// blockedFix tells what to change so that a run that cannot start does.
// sandboxText tells the bounds of the sandbox of a job; "none" without one.
function sandboxText(sb) {
  if (!sb) return t("なし（許したコマンドは acron の権限で動きます）");
  const list = xs => xs?.length ? `<span class="mono">${xs.map(esc).join(", ")}</span>` : "";
  const read = [...(sb.read || []), ...(sb.write || [])]; // a place written is read too
  return `<div>${t("読める: 作業ディレクトリ")}${read.length ? t("、") + list(read) : ""}${t("（ほかのホームの下は読めない）")}</div>
    <div>${t("書ける: 作業ディレクトリ")}${sb.write?.length ? t("、") + list(sb.write) : ""}</div>
    <div>${t("つなげる先: ")}${sb.network?.length ? list(sb.network) : t("なし")}</div>
    ${sb.allow_bash ? `<div>${t("どの Bash のコマンドも確認なしで動く（allow_bash）")}</div>` : ""}`;
}

function blockedFix(w) {
  const g = w?.group || "";
  if (w?.kind === "undefined") return t("~/.acron/groups/{g}.yaml でグループ {g} を定義するか、ジョブの groups を直してください", { g });
  if (w?.kind === "too_heavy") return t("ジョブの weight を {max} 以下にするか、グループ {g} の max_concurrent を増やしてください", { g, max: w.max ?? "" });
  return "";
}

// renderBlockedAlert tells, on the jobs page, of the runs that cannot start
// until their job or group is changed: they never start as they are.
function renderBlockedAlert() {
  if (!blockedRuns.length) return "";
  return `<section class="file-errors" role="alert">
    ${t("<b>起動できないジョブが {n} 件あります。</b>ジョブかグループを直すまで、待ち続けます。", { n: blockedRuns.length })}
    <ul>${blockedRuns.map(b => `<li><button class="link" data-qjob="${esc(b.job)}">${esc(b.job)}</button>: ${esc(b.reason)}${t("。")}${esc(blockedFix(b.wait))}</li>`).join("")}</ul>
  </section>`;
}

// renderBlockedPanel shows the runs that cannot start apart from the queue,
// with no place in it, and what to change.
function renderBlockedPanel() {
  const bs = queue?.blocked || [];
  if (!bs.length) return "";
  return `<section class="panel">
    <h3 class="panel-title error">${t("起動できない実行")} <span class="muted">${t("{n} 件 · ジョブかグループを直すまで起動しません", { n: bs.length })}</span></h3>
    <div class="lanes">${bs.map(r => `<div class="lane">
      <div class="lane-head"><button class="qchip blocked" data-qjob="${esc(r.job)}" title="${esc([r.reason, blockedFix(r.wait)].filter(Boolean).join("\n"))}">
        <span class="qname">${esc(r.job)}</span>${waitBadge(r)}</button></div>
      <div class="lane-body">${esc(r.reason || "")} <span class="muted">${t("（{d} 待っています）", { d: `<span data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span>` })}</span><div class="desc">${esc(blockedFix(r.wait))}</div></div>
    </div>`).join("")}</div>
  </section>`;
}

// renderQueuePage shows the slots of each group with the runs in them and
// the runs that wait for them, then the whole queue in its order, then the
// next run of the jobs that run next, with the groups whose slots they take.
// renderTimelinePage draws the runs of the jobs over time, one row a job,
// under their groups, with the runs planned after now.
function renderTimelinePage() {
  const tl = timeline;
  if (!tl) return `<main><div class="col"><section class="panel"><div class="empty">${t("読み込み中…")}</div></section></div></main>`;
  const from = Date.parse(tl.from), to = Date.parse(tl.to), now = Date.parse(tl.now);
  const pct = t => Math.min(100, Math.max(0, (t - from) / (to - from) * 100));
  const span = (a, b) => [pct(a), Math.max(pct(b) - pct(a), 0.25)];
  // Ticks at whole hours (or days) of the time zone of acron.
  const step = (timelineHours <= 1 ? 0.25 : timelineHours <= 3 ? 0.5 : timelineHours <= 6 ? 1 : timelineHours <= 24 ? 3 : 24) * 3600e3;
  const offset = Date.parse(wall(new Date(from), tz) + ":00Z") - from;
  const ticks = [];
  for (let t = Math.ceil((from + offset) / step) * step - offset; t <= to; t += step) ticks.push(t);
  const tickLabel = t => timelineHours > 24 ? wall(new Date(t), tz).slice(5, 10).replace("-", "/") : wall(new Date(t), tz).slice(11, 16);
  const nowLine = `<line x1="${pct(now)}%" x2="${pct(now)}%" y1="0" y2="100%" class="tl-now"/>`;
  const gridLines = ticks.map(t => `<line x1="${pct(t)}%" x2="${pct(t)}%" y1="0" y2="100%" class="tl-grid"/>`).join("");
  // The text over a bar is made when the pointer comes on it (tip): making it
  // for each of thousands of runs at each refresh took most of the time.
  tlTips = [];
  const tip = f => `data-tip="${tlTips.push(f) - 1}"`;
  // The bars come with z, how high they are drawn: the plans and the waits
  // under the runs, a failure over the successes next to it (a bin of
  // failures over the bins of successes of a busy job, a failed job over
  // the others in a folded group), and the runs going on over all. who goes
  // before the texts over the bars: the name of the job in a folded group,
  // where the bars of its jobs are on one row.
  const order = ["skipped", "no_items", "success", "stopped", "aborted", "denied", "timeout", "failed"];
  const z = status => order.includes(status) ? 2 + order.indexOf(status) : 2 + order.length;
  const runBars = (j, who) => j.runs.flatMap(r => {
    const start = Date.parse(r.started_at), end = r.finished_at ? Date.parse(r.finished_at) : now;
    const label = () => `${who}#${r.id} ${statusLabel[r.status] || r.status} ${fmtTime(r.started_at)}${r.finished_at ? ` – ${fmtTime(r.finished_at)}` : ""}${r.duration_note === "long" ? t("（ふだんより長い）") : r.duration_note === "short" ? t("（ふだんより短い）") : ""}`;
    const attrs = `data-tl-job="${esc(j.name)}" data-tl-run="${r.id}"`;
    if (r.status === "skipped" || r.status === "no_items") {
      return [{ z: z(r.status), svg: `<circle cx="${pct(start)}%" cy="11" r="3" class="tl-dot tl-${r.status}" ${attrs} ${tip(label)}/>` }];
    }
    const out = [];
    if (r.queued_at) {
      const [x, w] = span(Date.parse(r.queued_at), r.status === "queued" ? now : start);
      out.push({ z: 1, svg: `<rect x="${x}%" y="6" width="${w}%" height="10" class="tl-wait" ${attrs} ${tip(() => `${who}#${r.id} ` + t("待ち行列 {at} から", { at: fmtTime(r.queued_at) }))}/>` });
    }
    if (r.status !== "queued") {
      const [x, w] = span(start, end);
      out.push({ z: z(r.status), svg: `<rect x="${x}%" y="4" width="${w}%" height="14" rx="2" class="tl-run tl-${r.status}${r.duration_note ? " tl-note" : ""}" ${attrs} ${tip(label)}/>` });
    }
    return out;
  });
  // The runs of a busy job come in bins (a bar of runs close in time).
  const binBars = (j, who) => (j.bins || []).map(b => {
    const [x, w] = span(Date.parse(b.from), Date.parse(b.to));
    const label = () => who + t("{n} 回 {from} – {to}", { n: b.runs, from: fmtTime(b.from), to: fmtTime(b.to) }) + (b.failed ? t("（失敗 {n} 回）", { n: b.failed }) : "");
    return { z: z(b.status), svg: `<rect x="${x}%" y="4" width="${w}%" height="14" rx="2" class="tl-run tl-bin tl-${b.status}" data-tl-job="${esc(j.name)}" data-tl-run="${b.run_id}" ${tip(label)}/>` };
  });
  const planBars = (j, who) => j.planned.map(p => {
    const at = Date.parse(p.at);
    if (p.deadline) {
      const [x, w] = span(at, Math.min(Date.parse(p.deadline), to));
      return { z: 0, svg: `<rect x="${x}%" y="5" width="${w}%" height="12" rx="2" class="tl-window" ${tip(() => who + t("{from} – {to} のどこかで実行（期限内に実行）", { from: fmtTime(p.at), to: fmtTime(p.deadline) }))}/>` };
    }
    const [x, w] = span(at, at + (j.median_seconds || 0) * 1000);
    return { z: 0, svg: `<rect x="${x}%" y="5" width="${w}%" height="12" rx="2" class="tl-plan" ${tip(() => who + t("予定 {at}", { at: fmtTime(p.at) }) + (j.median_seconds ? t("（ふだん {d}）", { d: dur(j.median_seconds) }) : ""))}/>` };
  });
  // bars draws the bars of the jobs on one track, low z first.
  const bars = (js, named) => js.flatMap(j => {
    const who = named ? j.name + " " : "";
    return [...planBars(j, who), ...binBars(j, who), ...runBars(j, who)];
  }).sort((a, b) => a.z - b.z).map(b => b.svg).join("");
  const row = j => `<div class="tl-row">
      <button class="tl-name" data-tl-job="${esc(j.name)}" title="${esc(stateLabel[j.state] || j.state)}"><span class="state s-${j.state}"><span class="dot"></span></span>${esc(j.name)}</button>
      <svg class="tl-track" height="22" role="img" aria-label="${esc(t("{name} の実行", { name: j.name }))}">${gridLines}${bars([j], false)}${nowLine}</svg>
    </div>`;
  // A folded group is one row of the bars of all its jobs, fainter alone than
  // where they overlap: a group of many jobs that run once each shows when
  // they ran, how many at a time, and which failed, without a row for each.
  const summary = js => `<div class="tl-row tl-summary"><span class="tl-name"></span>
      <svg class="tl-track" height="22" role="img" aria-label="${esc(t("{n} 件のジョブの実行", { n: js.length }))}">${gridLines}${bars(js, true)}${nowLine}</svg>
    </div>`;
  // A job with nothing in the span, such as a job that ran once a day ago on
  // the timeline of an hour, is left out unless timelineAll; a job to see to
  // stays, though its run is before the span.
  const attention = j => toSeeTo(j) || j.state === "overdue";
  const quiet = j => !j.runs.length && !(j.bins || []).length && !j.planned.length && !attention(j);
  const hidden = tl.jobs.filter(quiet).length;
  // The jobs to see to first, then those running or waiting, then the one
  // that ran last first, then the one planned first, then by name. While a
  // mouse is over the timeline, in the order last drawn (a job not in it
  // after those in it).
  const keys = new Map(tl.jobs.map(j => [j.name, {
    rank: attention(j) ? 0 : j.state === "running" || j.state === "queued" ? 1 : 2,
    last: Math.max(-Infinity, ...j.runs.map(r => Date.parse(r.started_at)), ...(j.bins || []).map(b => Date.parse(b.to))),
    next: Math.min(Infinity, ...j.planned.map(p => Date.parse(p.at))),
  }]));
  const frozen = overTimeline && timelineOrder.length ? new Map(timelineOrder.map((name, i) => [name, i])) : null;
  const pos = j => frozen?.get(j.name) ?? Infinity;
  // A difference of two infinities is NaN, which goes on to the next key.
  const shown = tl.jobs.filter(j => timelineAll || !quiet(j)).sort((a, b) => {
    const x = keys.get(a.name), y = keys.get(b.name);
    return (frozen ? pos(a) - pos(b) : 0) || x.rank - y.rank || y.last - x.last || x.next - y.next || (a.name < b.name ? -1 : 1);
  });
  timelineOrder = shown.map(j => j.name);
  // Under the groups, as the grouped list: a job in two groups is under both.
  // A group whose jobs are all left out is too; the head of a group tells
  // how many of its jobs it shows, of how many.
  const grouped = tl.jobs.some(j => j.groups.length);
  const sections = [];
  for (const g of [...new Set(shown.flatMap(j => j.groups))].sort()) {
    sections.push([g, shown.filter(j => j.groups.includes(g)), tl.jobs.filter(j => j.groups.includes(g)).length]);
  }
  const none = shown.filter(j => !j.groups.length);
  if (none.length) sections.push(["", none, tl.jobs.filter(j => !j.groups.length).length]);
  const body = !tl.jobs.length ? `<div class="empty">${t("ジョブはまだありません。")}</div>`
    : !shown.length ? `<div class="empty">${t("期間の中で動いたジョブはありません。")}</div>`
    : !grouped ? shown.map(row).join("")
    : sections.map(([g, js, all]) => {
      const key = "tl:" + g, open = !folded.has(key);
      // Folded, as in the grouped list: how many of its jobs to see to.
      const bad = js.filter(toSeeTo).length;
      return `<div class="tl-group"><button class="fold" data-fold="${esc(key)}" aria-expanded="${open}">${open ? "▾" : "▸"} ${g ? t("グループ {name}", { name: esc(g) }) : t("グループなし")} <span class="muted">${js.length < all ? `${js.length} / ${all}` : all}</span>${!open && bad ? ` · <span class="error">${t("要対応 {n}", { n: bad })}</span>` : ""}</button></div>${open ? js.map(row).join("") : summary(js)}`;
    }).join("");
  const quietLine = !hidden ? ""
    : `<div class="tl-quiet">${timelineAll ? `<button class="link" data-tl-all>${t("期間の中で動きのないジョブを隠す")}</button>`
      : `${t("期間の中で動きのない {n} 件を隠しています", { n: hidden })} · <button class="link" data-tl-all>${t("すべてを表示")}</button>`}</div>`;
  const hoursBtn = (h, label) => `<button class="chip ${timelineHours === h ? "on" : ""}" data-tl-hours="${h}" aria-pressed="${timelineHours === h}">${label}</button>`;
  return `<main><div class="col"><section class="panel timeline">
    <div class="filters" role="group" aria-label="${t("期間")}"><span class="filter-label">${t("期間")}</span>${hoursBtn(1, t("1 時間"))}${hoursBtn(3, t("3 時間"))}${hoursBtn(6, t("6 時間"))}${hoursBtn(24, t("24 時間"))}${hoursBtn(168, t("7 日"))}
      <span class="tl-legend"><i class="tl-key tl-success"></i>${t("成功")} <i class="tl-key tl-failed"></i>${t("失敗")} <i class="tl-key tl-running"></i>${t("実行中")} <i class="tl-key tl-wait"></i>${t("待ち行列")} <i class="tl-key tl-plan"></i>${t("予定")} <i class="tl-key tl-window"></i>${t("期限内に実行")}</span></div>
    <div class="tl-row tl-axis"><span class="tl-name"></span><div class="tl-ticks">${ticks.filter((t, i) => pct(t) > 2 && pct(t) < 96 && (innerWidth >= 700 || ticks.length <= 6 || i % 2 === 0)).map(t => `<span style="left:${pct(t)}%">${tickLabel(t)}</span>`).join("")}<span class="tl-now-label" style="left:${pct(now)}%">${t("今")}</span></div></div>
    ${body}${quietLine}
    <div class="desc" style="padding:10px 12px">${defaultHistoryDays ? t("棒にポインターを合わせると詳細、クリックするとその実行の出力を開きます。予定の長さは、ふだんの実行時間（直近の成功の中央値）です。実行の記録は、ジョブごとに直近 {n} 回（ジョブの history）と、{d} 日以内の実行（history_days）を残すので、それより前は描けないことがあります。", { n: defaultHistory || 100, d: defaultHistoryDays }) : t("棒にポインターを合わせると詳細、クリックするとその実行の出力を開きます。予定の長さは、ふだんの実行時間（直近の成功の中央値）です。実行の記録は、ジョブごとに直近 {n} 回（ジョブの history）と最後の成功などだけを残すので、それより前は描けません。", { n: defaultHistory || 100 })}${grouped ? " " + t("折りたたんだグループは、そのジョブの実行を 1 行に重ねて描きます。重なるところほど濃くなります。") : ""}</div>
  </section></div></main>`;
}

function renderQueuePage() {
  if (!queue) return `<main><section class="panel"><div class="empty">${t("読み込み中…")}</div></section></main>`;
  const gs = queue.groups || [];
  const lane = (title, sub, cells, waiting, attrs = "") => `<div class="lane" ${attrs}>
      <div class="lane-head">${title}${sub ? `<div class="desc">${sub}</div>` : ""}</div>
      <div class="lane-body">${cells}<div class="qchips">${waiting.length ? waiting.map(queueChip).join("") : `<span class="muted">${t("waiting なし")}</span>`}</div></div>
    </div>`;
  const inGroup = (list, g) => list.filter(r => (r.groups || []).includes(g));
  const lanes = gs.map(g => {
    const running = inGroup(queue.running, g.name);
    // With a filter, the slots that the runs of other jobs take stay, without
    // their names: they are why the runs shown wait.
    const others = Math.max(0, g.in_use - running.reduce((n, r) => n + r.weight, 0));
    const free = Math.max(0, g.max_concurrent - g.in_use);
    const over = g.in_use > g.max_concurrent;
    const cells = `<div class="slots" style="grid-template-columns: repeat(${Math.max(g.max_concurrent, g.in_use)}, minmax(0, 1fr))">
      ${running.map(slotCell).join("")}${others ? `<span class="slot other" style="grid-column: span ${others}" title="${t("絞り込みに合わないジョブの実行が使っている slot")}">${t("ほかのジョブ")}</span>` : ""}${Array.from({ length: free }, () => `<span class="slot free">${t("空き slot")}</span>`).join("")}</div>`;
    const sub = [`slot <b class="${over ? "error" : ""}">${g.in_use} / ${g.max_concurrent}</b>`, esc(groupRules(g)),
      g.next_start_at ? t("次の起動 {at} 以降", { at: fmtTime(g.next_start_at) }) : ""].filter(Boolean).join(" · ");
    return lane(`<button class="link" data-qgroup="${esc(g.name)}" title="${t("このグループのジョブを一覧で見る")}">${esc(g.name)}</button>`, sub, cells, inGroup(queue.queued, g.name));
  });
  const plainRunning = queue.running.filter(r => !(r.groups || []).length);
  const plainQueued = queue.queued.filter(r => !(r.groups || []).length);
  if (plainRunning.length || plainQueued.length || !lanes.length) {
    const cells = plainRunning.length ? `<div class="slots plain">${plainRunning.map(r => slotCell({ ...r, weight: 1 })).join("")}</div>` : "";
    lanes.push(lane(`<b>${t("グループなし")}</b>`, t("slot を使いません。waiting になるのは停止時間帯や再試行のときです"), cells, plainQueued));
  }
  const rows = queue.queued.map(r => `<tr data-qjob="${esc(r.job)}">
      <td class="nowrap">${r.position}</td>
      <td><div class="name">${esc(r.job)}</div><div class="desc">#${r.run_id} · ${triggerLabel[r.trigger] || esc(r.trigger)}${r.weight > 1 ? ` · slot ${r.weight}` : ""}</div></td>
      <td class="nowrap hide-sm"><span data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span><div class="desc">${t("{at} から", { at: fmtTime(r.queued_at) })}</div></td>
      <td>${waitBadge(r)} <span class="queue-reason">${esc(r.reason || t("スケジューラがまだ見ていません"))}</span>${r.holds_back ? `<div class="desc">${t("後ろの実行を止めています")}</div>` : ""}</td>
      <td class="nowrap">${r.deadline ? `${fmtTime(r.deadline)} ${r.on_deadline === "overdue" ? t("遅延") : t("スキップ")}<div class="desc qdeadline" data-until="${esc(r.deadline)}">${remaining(r.deadline)}</div>` : '<span class="muted">—</span>'}</td>
      <td class="hide-sm">${(r.groups || []).length ? r.groups.map(esc).join(", ") : '<span class="muted">—</span>'}</td>
    </tr>`).join("");
  // How long the run may take its slots: the usual time of its job, only a
  // hint until 10 runs succeeded.
  const usual = du => !du ? '<span class="muted">—</span>'
    : du.tentative ? `<span class="muted">${t("{d}ほど（参考値）", { d: dur(du.median_seconds) })}</span>` : dur(du.median_seconds);
  const nextRows = (upcoming || []).map(j => `<tr data-qjob="${esc(j.name)}">
      <td class="nowrap">${fmtTime(j.next_run_at)}<div class="desc">${rel(j.next_run_at)}</div>${j.deadline ? `<div class="desc">${t("期限 {at}", { at: fmtTime(j.deadline) })}</div>` : ""}</td>
      <td><div class="name">${esc(j.name)}</div><div class="desc">${esc(j.schedule_text)}${j.state === "running" || j.state === "queued" ? ` · ${stateLabel[j.state]}` : ""}</div></td>
      <td class="nowrap hide-sm">${usual(j.usual_duration)}</td>
      <td class="hide-sm">${(j.groups || []).length ? j.groups.map(esc).join(", ") + (j.weight > 1 ? ` · slot ${j.weight}` : "") : '<span class="muted">—</span>'}</td>
    </tr>`).join("");
  const filtered = tagFilter.length || groupFilter;
  const filters = renderFilters(true);
  return `<main class="queue-page">
    ${filters ? `<section class="panel">${filters}${filtered ? `<div class="desc" style="padding:0 12px 10px">${t("絞り込みに合うジョブの実行だけを出しています。番号は待ち行列の全体での順番です。")}</div>` : ""}</section>` : ""}
    ${renderBlockedPanel()}
    <section class="panel">
      <h3 class="panel-title">${t("slot と waiting")}</h3>
      <div class="lanes">${lanes.join("")}</div>
    </section>
    <section class="panel">
      <h3 class="panel-title">${t("待ち行列")} <span class="muted">${t("{n} 件 · スケジューラが判定する順（スキップされる時刻や期限が近いものが先、次に積まれた順）", { n: queue.queued.length })}</span></h3>
      ${rows ? `<table><thead><tr><th>#</th><th>${t("ジョブ")}</th><th class="hide-sm">${t("待った時間")}</th><th>${t("理由")}</th><th class="nowrap">${t("スキップ / 遅延")}</th><th class="hide-sm">${t("グループ")}</th></tr></thead><tbody>${rows}</tbody></table>`
        : `<div class="empty">${filtered ? t("絞り込みに合う、待っている実行はありません。") : t("待っている実行はありません。")}</div>`}
    </section>
    <section class="panel">
      <h3 class="panel-title">${t("次の予定")} <span class="muted">${t("ジョブごとに次の 1 回 · 近い順に {n} 件まで", { n: upcomingLimit })}</span></h3>
      ${nextRows ? `<table><thead><tr><th>${t("予定")}</th><th>${t("ジョブ")}</th><th class="hide-sm">${t("ふだんの実行時間")}</th><th class="hide-sm">${t("グループ")}</th></tr></thead><tbody>${nextRows}</tbody></table>`
        : `<div class="empty">${filtered ? t("絞り込みに合う予定はありません。") : t("次の予定はありません。")}</div>`}
    </section>
  </main>`;
}

// logo is the icon of acron before the name in the headers.
const logo = `<img class="logo" src="/logo.svg" alt="" width="40" height="38">`;

// Which daemon this is: the name it has in config.yaml (GET /instance, told
// before the login), or else the address when it is not the default one, so
// that the pages of two daemons on one machine are told apart.
let instanceName = "";
// instanceOIDC names the provider the people log in with (server.oidc), for
// the button of the page before the login; "" for none.
let instanceOIDC = "";
fetch("/instance", { cache: "no-store" }).then(r => r.ok ? r.json() : {}).then(b => {
  instanceName = (b && b.name) || "";
  instanceOIDC = (b && b.oidc) || "";
  if ($app.querySelector(".login")) renderLogin(); else showInstance();
}).catch(() => {});
const loopback = ["127.0.0.1", "localhost", "[::1]"].includes(location.hostname);
const nonDefaultAddr = () => loopback && location.port && location.port !== "7319" ? location.host : "";
const instanceLabel = () => instanceName || nonDefaultAddr();
// brand is acron in the header, with the label of the daemon after it.
const brand = () => `<h1>${logo}acron${instanceLabel() ? `<span class="instance" title="${esc(t("この daemon の名前（config.yaml の name）。名前がなければアドレス"))}">${esc(instanceLabel())}</span>` : ""}</h1>`;
function showInstance() {
  document.title = instanceLabel() ? `${instanceLabel()} · acron` : "acron";
  $app.querySelectorAll("h1").forEach(h => { const tmp = document.createElement("div"); tmp.innerHTML = brand(); h.replaceWith(tmp.firstChild); });
}

function renderLogin() {
  // With more than one daemon, tell which one this is and how to open it:
  // acron ui of its data directory. The directory is not told before the
  // login (it names the user); only the name and the address.
  const which = instanceName ? `<b>${esc(instanceName)}</b>${t("、")}${esc(location.host)}` : nonDefaultAddr() ? `<b>${esc(location.host)}</b>` : "";
  $app.innerHTML = `<div class="login">${brand()}
    ${instanceOIDC ? `<p><a class="oidc-login" href="/login/oidc">${t("{name} でログイン", { name: esc(instanceOIDC) })}</a></p>
    <p class="muted">${t("daemon のマシンでは、ターミナルの acron ui でも開けます。")}</p>` : ""}
    ${instanceOIDC ? "" : which ? `<p>${t("この daemon（{which}）のダッシュボードを開くには、その daemon のデータディレクトリを ACRON_HOME にして、ターミナルで次のコマンドを実行してください。", { which })}</p>
    <pre>ACRON_HOME=${esc(t("<データディレクトリ>"))} acron ui</pre>
    <p class="muted">${t("既定のデータディレクトリ（~/.acron）の daemon は、acron ui だけで開けます。")}</p>`
    : `<p>${t("ダッシュボードを開くには、ターミナルで次のコマンドを実行してください。")}</p><pre>acron ui</pre>`}</div>`;
  showInstance();
}

// recentRuns shows the latest runs of a job as marks, oldest first: each
// opens its run.
function recentRuns(j) {
  const runs = j.recent_runs || [];
  if (!runs.length) return '<span class="muted">—</span>';
  const mark = r => ["failed", "timeout", "aborted", "denied"].includes(r.status) ? "✕" : "<i></i>";
  return `<span class="recent">${runs.map(r => `<button class="rd st-${r.status}" data-job="${esc(j.name)}" data-run="${r.id}"
    title="#${r.id} ${fmtTime(r.started_at)} ${statusLabel[r.status]}${r.error ? `: ${esc(r.error)}` : ""}" aria-label="#${r.id} ${statusLabel[r.status]}">${mark(r)}</button>`).join("")}</span>`;
}

// go goes from the summary page to one of its pages, in the same window.
function go(hash) { navDepth++; location.hash = hash; }
// goBack goes back to the page before, or to the summary page.
function goBack() {
  if (editing && !confirm(t("編集中の内容を破棄します。"))) return;
  editing = null;
  if (navDepth > 0) { navDepth--; history.back(); } else location.hash = "#compact";
}

// openBrowser opens the full dashboard at hash in the browser: from the app
// of acron, which defines window.acronApp, the app logs the browser in and
// opens it; in a browser, another tab.
function openBrowser(hash) {
  if (window.acronApp?.open) return window.acronApp.open(hash);
  window.open("/" + hash, "_blank", "noopener");
}

// runRef names a run for an agent: the job and the run, as get_log of the
// MCP takes them, so that one can paste it to Claude.
function runRef(name, id) { return `job: ${name}, run: ${id}`; }

// copyBtn is a button that copies text, which a click on [data-copy] does.
function copyBtn(text, label) {
  return ` <button class="copy" data-copy="${esc(text)}" title="${esc(label)}" aria-label="${esc(label)}">⧉</button>`;
}

// copyText puts text on the clipboard: through the app of acron, whose page
// may not write the clipboard itself; in a browser, the Clipboard API, or
// the old way where the page is not a secure context (plain HTTP).
async function copyText(text) {
  if (window.acronApp?.copy) return window.acronApp.copy(text);
  if (navigator.clipboard?.writeText) {
    try { await navigator.clipboard.writeText(text); return; } catch {}
  }
  const ta = document.createElement("textarea");
  ta.value = text; ta.setAttribute("readonly", ""); ta.style.position = "fixed"; ta.style.opacity = "0";
  document.body.append(ta); ta.select();
  try { document.execCommand("copy"); } finally { ta.remove(); }
}

// browserHash is the page of the full dashboard for the page shown now.
function browserHash() {
  if (view === "cjob" && selected) return "#jobs/" + encodeURIComponent(selected) + (logRun ? "/" + logRun : "");
  return view === "compact" ? "#overview" : "#jobs";
}

// compactHead is the header of the summary page and its pages: a way back
// on these, and a way to the full dashboard in the browser.
function compactHead(back) {
  return `<header class="c-head">${back ? `<button class="c-back" data-back>${t("← まとめ")}</button>` : brand()}
      <div class="updated">${lastError ? `<span class="error">${t("更新失敗: ")}${esc(lastError)}</span>` : new Date().toLocaleTimeString(locale(), { timeZone: tz, hourCycle: "h23", hour: "2-digit", minute: "2-digit" })}</div>
      ${viewerBadge()}
      <button id="lang" class="logout" title="${t("表示の言語を切り替えます（このブラウザーに覚えます）")}">${uiLang === "en" ? "日本語" : "EN"}</button>
      <button class="logout c-icon" data-browser title="${t("このページをブラウザーのダッシュボードで開きます")}" aria-label="${t("このページをブラウザーのダッシュボードで開きます")}"><svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M9 2h5v5M14 2 7.5 8.5M12 9.5V13a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg></button></header>`;
}

// compactReason tells why a job is to be seen to, in a line or two.
function compactReason(j) {
  return j.state === "blocked" ? [j.queue_reason, blockedFix(j.queue_wait)].filter(Boolean).join(t("。"))
    : j.state === "overdue" ? (j.deadline ? t("{at} の期限を過ぎています", { at: fmtTime(j.deadline) }) : t("期限を過ぎています"))
    : j.state === "queued" ? (j.queue_reason || "")
    : [j.last_run ? `${statusLabel[j.last_run.status] || j.last_run.status} ${fmtTime(j.last_run.started_at)}` : "", j.consecutive_failures > 1 ? t("{n} 回続けて失敗", { n: j.consecutive_failures }) : "", ["failing", "stopped"].includes(j.state) && j.last_run?.error ? firstLine(j.last_run.error) : ""].filter(Boolean).join(" · ");
}

// renderCompactPage is a page gone to from the summary page: the detail of
// a job, or the jobs in a state, in one narrow column.
function renderCompactPage() {
  if (view === "cjob") {
    return compactHead(true) + `<main class="compact">${detail ? renderDetail() : `<section class="panel"><div class="empty">${t("読み込み中…")}</div></section>`}</main>`;
  }
  const rows = (cjobs || []).map(j => `<li class="c-row c-link" data-cjob="${esc(j.name)}">
      <span class="state s-${j.state}"><span class="dot"></span></span>
      <div class="c-main"><span class="c-job">${esc(j.name)}</span> <span class="desc">${esc(j.schedule_text)}</span>
        <div class="desc c-reason">${esc(compactReason(j))}</div></div>
      <span class="c-time">${j.next_run_at ? fmtTime(j.next_run_at) : ""}</span>
    </li>`).join("");
  return compactHead(true) + `<main class="compact"><section class="panel c-sec">
    <h3 class="panel-title"><span class="state s-${esc(cstate)}"><span class="dot"></span>${esc(stateLabel[cstate] || cstate)}</span> <span class="muted">${(cjobs || []).length}</span></h3>
    ${cjobs === null ? `<div class="c-empty">${t("読み込み中…")}</div>` : rows ? `<ul class="c-list">${rows}</ul>` : `<div class="c-empty">${t("{state}のジョブはありません。", { state: esc(stateLabel[cstate] || cstate) })}</div>`}
  </section></main>`;
}

// compactAct runs a job now or stops (or takes off the queue) its run, from
// the summary page.
// toSeeTo reports whether a job is to see to: failing, unless its failure
// was marked as handled, or blocked.
const toSeeTo = j => (j.state === "failing" && !j.acknowledged) || j.state === "blocked";

// ackText tells a failure marked as handled: which run, by whom (named as
// in the audit, from its kind:name), when, and the note.
function ackText(a) {
  const i = a.by.indexOf(":");
  const who = whoLabel(i < 0 ? { kind: "", name: a.by } : { kind: a.by.slice(0, i), name: a.by.slice(i + 1) });
  return t("失敗は対応済みです（#{run}、{who}、{at}）", { run: a.run_id, who, at: fmtTime(a.at) }) + (a.note ? `: ${a.note}` : "");
}

// ackFormOf is the form that marks the failure of a job as handled, with a
// note. It is a form in the page, not a prompt: the window of the app
// shows no dialogs of JavaScript.
const ackFormOf = name => `<form class="ack-form" data-ack-form="${esc(name)}">
    <input name="note" maxlength="500" placeholder="${t("何をしたか（任意）")}" aria-label="${t("何をしたか（任意）")}">
    <button type="submit">${t("対応済みにする")}</button><button type="button" data-ack-cancel>${t("キャンセル")}</button>
    <div class="desc">${t("失敗に対応したことにします。ジョブは失敗のままですが、次にまた失敗するまで要対応に出ません。")}</div>
  </form>`;

function openAck(name) {
  ackForm = name;
  render();
  $app.querySelector("form[data-ack-form] input")?.focus();
}

$app.addEventListener("submit", async e => {
  const f = e.target.closest?.("form[data-ack-form]");
  if (!f) return;
  e.preventDefault();
  const note = f.elements.note.value.trim();
  try {
    await api(`/api/jobs/${encodeURIComponent(f.dataset.ackForm)}/acknowledge`, { method: "POST", body: JSON.stringify(note ? { note } : {}) });
    ackForm = null;
  } catch (err) { alert(err.message); }
  await refresh();
});
$app.addEventListener("click", e => {
  if (!e.target.closest?.("[data-ack-cancel]")) return;
  ackForm = null;
  render();
});

async function compactAct(action, name) {
  if (action === "ack") return openAck(name);
  const n = encodeURIComponent(name);
  try {
    if (action === "cancel") {
      if (!confirm(t("「{name}」の実行中のものを止め、待っている実行を取り消します。", { name }))) return;
      await api(`/api/jobs/${n}/cancel`, { method: "POST" });
    } else {
      const r = await api(`/api/jobs/${n}/run`, { method: "POST" });
      if (r?.status === "queued") alert(t("待ち行列で待っています。"));
    }
  } catch (e) { alert(e.message); }
  await refresh();
}

// summary is what the summary pages show, from compact: the warnings, the
// counts by state and the sections (what to see to, what runs, what waits,
// what comes next and what happened). web is for the overview of the
// dashboard, whose links go to its other pages; otherwise for the summary
// page of the app, whose links go to its own pages.
function summary(web) {
  const c = compact;
  const count = st => counts[st] || 0;
  const stat = (st, cls = "") => `<button class="c-stat ${cls} ${count(st) ? "" : "zero"}" ${web ? "data-ostate" : "data-cstate"}="${st}" title="${esc(stateDesc[st] || "")}"><b>${count(st)}</b>${stateLabel[st]}</button>`;
  const job = name => `<button class="link c-job" ${web ? "data-qjob" : "data-cjob"}="${esc(name)}">${esc(name)}</button>`;
  const btn = (action, name, label, cls = "") => `<button class="c-act ${cls}" data-cact="${action}" data-cname="${esc(name)}">${label}</button>`;
  const warn = [
    ...daemonWarnings.filter(w => w.kind === "scheduler_stalled").map(() => t("<b>スケジューラが止まっています。</b><code>acron restart</code> で再起動してください。")),
    ...(fileErrors.length ? [t("<b>使えないジョブファイルが {n} 件あります。</b>", { n: fileErrors.length })] : []),
  ];
  const attention = c.attention.map(j => `<li class="c-row">
      <span class="state s-${j.state}" title="${esc(stateDesc[j.state] || "")}"><span class="dot"></span></span>
      <div class="c-main">${job(j.name)} <span class="desc">${stateLabel[j.state]}</span><div class="desc c-reason">${esc(compactReason(j))}</div>${ackForm === j.name ? ackFormOf(j.name) : ""}</div>
      ${j.state === "failing" || j.state === "overdue" ? btn("run", j.name, t("今すぐ実行")) : ""}${j.state === "failing" && ackForm !== j.name ? btn("ack", j.name, t("対応済みにする")) : ""}
    </li>`).join("");
  const running = c.running.map(r => {
    const du = r.du, mid = du && !du.tentative ? du.median_seconds : 0;
    const to = mid ? new Date(Date.parse(r.started_at) + mid * 1000).toISOString() : r.timeout_at;
    return `<li class="c-row">
      <span class="state s-running"><span class="dot"></span></span>
      <div class="c-main">${job(r.job)} <span class="desc" data-since="${esc(r.started_at)}">${elapsed(r.started_at)}</span>
        ${to ? `<span class="bar c-bar" title="${mid ? t("ふだん {d}", { d: dur(mid) }) : t("タイムアウトまで")}"><i data-progress="${esc(r.started_at)}|${esc(to)}"></i></span>` : ""}
        ${r.run && du ? runningNote(r.run, du) : ""}</div>
      ${btn("cancel", r.job, t("止める"), "danger")}
    </li>`;
  }).join("");
  const q = c.queue;
  const slots = (q.groups || []).filter(g => g.in_use || (q.queued || []).some(r => (r.groups || []).includes(g.name)))
    .map(g => `<span class="c-slot ${g.in_use >= g.max_concurrent ? "full" : ""}" title="${esc(groupRules(g))}">${esc(g.name)} <b>${g.in_use}/${g.max_concurrent}</b></span>`).join("");
  const waiting = [...(q.blocked || []), ...(q.queued || [])].map(r => `<li class="c-row">
      <span class="qpos">${r.position || "—"}</span>
      <div class="c-main">${job(r.job)} ${waitBadge(r)} <span class="desc" data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span>
        ${r.deadline ? `<div class="desc">${esc(deadlineText(r))}</div>` : ""}</div>
      ${btn("cancel", r.job, t("取り消す"), "danger")}
    </li>`).join("");
  const next = c.next.map(j => `<li class="c-row">
      <span class="c-time">${fmtTime(j.next_run_at)}</span>
      <div class="c-main">${job(j.name)} <span class="desc">${rel(j.next_run_at)}</span></div>
      ${j.state === "running" || j.state === "queued" ? "" : btn("run", j.name, t("今すぐ実行"))}
    </li>`).join("");
  const seen = eventsSeen ?? 0;
  const events = c.recent.map(e => `<li class="c-row ${e.id > seen ? "unread" : ""}">
      <span class="c-time">${fmtTime(e.at)}</span>
      <div class="c-main">${e.job ? job(e.job) : ""} <span class="${eventClass(e)}">${esc(e.text)}</span></div>
    </li>`).join("");
  const sec = (title, body, empty, extra = "") => `<section class="panel c-sec"><h3 class="panel-title">${title}${extra}</h3>${body ? `<ul class="c-list">${body}</ul>` : `<div class="c-empty">${empty}</div>`}</section>`;
  return {
    warn: warn.map(w => `<section class="file-errors c-warn" role="alert">${w}</section>`).join(""),
    stats: `<section class="c-stats">${stat("failing", count("failing") > count("acknowledged") ? "bad" : "")}${stat("blocked", "bad")}${stat("overdue", "bad")}${stat("running")}${stat("queued")}</section>`,
    sections: [
      sec(t("要対応"), attention, t("ありません")),
      sec(t("実行中"), running, t("ありません")),
      sec(t("待ち行列"), waiting, t("待っている実行はありません"), slots ? `<div class="c-slots">${slots}</div>` : ""),
      sec(t("次の予定"), next, t("予定はありません")),
      sec(t("最近のお知らせ"), events, t("24 時間のお知らせはありません"), unread.length ? ` <button class="c-act" id="c-ack">${t("確認済みにする")}</button>` : ""),
    ],
  };
}

// renderCompact is the summary page of the app: one narrow column.
function renderCompact() {
  const head = compactHead(false);
  if (!compact) return head + `<main class="compact"><section class="panel"><div class="empty">${t("読み込み中…")}</div></section></main>`;
  const s = summary(false);
  return head + `<main class="compact">${s.warn}${s.stats}${s.sections.join("")}</main>`;
}

// renderOverview is the overview of the dashboard: the same as the summary
// page, the counts across the page and the sections in columns as wide as
// the window lets. The header of the dashboard tells the warnings.
function renderOverview() {
  if (!compact) return `<main class="overview"><section class="panel"><div class="empty">${t("読み込み中…")}</div></section></main>`;
  const s = summary(true);
  return `<main class="overview">${s.stats}<div class="o-grid">${s.sections.join("")}</div></main>`;
}

// viewerBadge tells who looks and what they may do, for a person the load
// balancer logged in.
function viewerBadge() {
  if (viewer?.kind !== "user") return "";
  const ro = viewer.role !== "write";
  return `<span class="viewer ${ro ? "ro-badge" : ""}" title="${esc(ro ? t("見るだけの権限です。操作するには server.users の write に入れてもらってください") : t("ジョブの操作もできる権限です"))}">${esc(viewer.name)} · ${ro ? t("見るだけ") : t("操作できます")}</span>`;
}

function render() {
  document.body.classList.toggle("ro", viewer?.role === "read");
  hideTip();
  if (view === "compact") {
    $app.innerHTML = renderCompact();
    const lb = document.getElementById("lang");
    if (lb) lb.onclick = () => {
      chosenLang = uiLang === "en" ? "ja" : "en";
      try { localStorage.setItem("acron.lang", chosenLang); } catch {}
      setLang(chosenLang); render();
    };
    $app.querySelectorAll("[data-cjob]").forEach(b => b.onclick = () => go("#job/" + encodeURIComponent(b.dataset.cjob)));
    $app.querySelectorAll("[data-browser]").forEach(b => b.onclick = () => openBrowser(browserHash()));
    $app.querySelectorAll("[data-cstate]").forEach(b => b.onclick = () => go("#state/" + b.dataset.cstate));
    $app.querySelectorAll("[data-cact]").forEach(b => b.onclick = () => compactAct(b.dataset.cact, b.dataset.cname));
    const ack = document.getElementById("c-ack");
    if (ack) ack.onclick = async () => {
      eventsSeen = unreadLast;
      try { localStorage.setItem("acron.eventsSeen", String(eventsSeen)); } catch {}
      await refresh();
    };
    return tick();
  }
  const count = st => counts[st] || 0;
  const all = Object.values(counts).reduce((a, b) => a + b, 0);
  const failing = count("failing") - count("acknowledged");
  const attention = failing + count("blocked");
  const shown = jobs;
  const grip = col => `<span class="grip" data-grip="${col}" title="${t("ドラッグで列の幅を変えます（ダブルクリックで戻します）")}"></span>`;
  const th = (key, label, col, cls = "") => {
    const on = sort.key === key, desc = sort.desc ?? naturalDesc[key];
    return `<th data-sort="${key}" data-col="${col}" class="${cls} ${on ? "sorted" : ""}" aria-sort="${on ? (desc ? "descending" : "ascending") : "none"}">${label}${on ? (desc ? " ↓" : " ↑") : ""}${grip(col)}</th>`;
  };
  // The widths dragged are used when the columns are all shown.
  const widths = colWidths && !matchMedia("(max-width: 700px)").matches ? colWidths : null;
  const colgroup = `<colgroup>${listCols.map(c => `<col data-col="${c}"${widths?.[c] ? ` style="width:${widths[c]}px"` : ""}>`).join("")}</colgroup>`;
  const tableAttrs = widths ? ` class="jobs fixed" style="width:max(100%, ${Object.values(widths).reduce((a, b) => a + b, 0) + 100}px)"` : ` class="jobs"`;
  const pages = byGroup ? 1 : Math.ceil(total / pageSize);
  const pager = pages > 1 ? `<div class="pager">
      <span>${page * pageSize + 1}–${Math.min((page + 1) * pageSize, total)} / ${total}</span>
      <button data-page="-1" ${page === 0 ? "disabled" : ""}>${t("前へ")}</button>
      <button data-page="1" ${page >= pages - 1 ? "disabled" : ""}>${t("次へ")}</button></div>` : "";
  const row = j => `
    <tr data-name="${esc(j.name)}" class="${j.name === selected ? "selected" : ""} ${j.state === "done" ? "done-row" : ""}">
      <td class="pick"><input type="checkbox" data-pick="${esc(j.name)}" ${checked.has(j.name) ? "checked" : ""} aria-label="${esc(t("{name} を選ぶ", { name: j.name }))}"></td>
      <td><span class="state s-${j.state}${j.acknowledged ? " acked" : ""}" title="${esc(j.acknowledged ? ackText(j.acknowledged) : stateDesc[j.state] || "")}"><span class="dot"></span>${stateLabel[j.state]}${j.acknowledged ? ` <span class="ack-mark">${t("対応済み")}</span>` : ""}</span></td>
      <td><div class="name">${esc(j.name)}${j.warnings?.length ? ` <span class="error" title="${t("定義に注意点があります")}">⚠</span>` : ""}</div>${j.description ? `<div class="desc one-line" title="${esc(j.description)}">${esc(j.description)}</div>` : ""}${tagsOf(j, 2)}${j.usage ? `<div class="desc">${t("7 日で {n} 回", { n: j.usage.runs_7d })}${j.usage.cost_usd_7d ? paren("$" + j.usage.cost_usd_7d.toFixed(2)) : ""}</div>` : ""}</td>
      <td class="hide-sm sched">${esc(j.schedule_text)}<div class="desc">${isOnce(j) ? t("1回だけ") + " · " : ""}${j.kind === "prompt" ? "claude" : "command"}</div></td>
      <td class="nowrap">${j.next_run_at ? `${fmtTime(j.next_run_at)}<div class="desc">${rel(j.next_run_at)}</div>` : '<span class="muted">—</span>'}</td>
      <td class="nowrap">${recentRuns(j)}</td>
      <td class="nowrap hide-sm">${j.last_success ? `<button class="last-ok" data-job="${esc(j.name)}" data-run="${j.last_success.id}">${fmtTime(j.last_success.started_at)}<div class="desc">${rel(j.last_success.started_at)}</div></button>` : '<span class="muted">—</span>'}</td>
    </tr>`;
  const rows = byGroup ? groupedRows(shown, row) : shown.map(row).join("");
  const filtering = tagFilter.length || groupFilter;

  const allShown = shown.length > 0 && shown.every(j => checked.has(j.name));
  const bulk = checked.size ? `<div class="bulk" role="toolbar" aria-label="${t("選んだジョブの操作")}">
      <b>${t("{n} 件を選択中", { n: checked.size })}</b>
      <button data-bulk="pause">${t("一時停止")}</button>
      <label class="toggle" title="${t("interruptible のジョブだけが止まります。ほかのジョブの実行中のものは最後まで動きます")}"><input type="checkbox" id="bulk-stop" ${bulkStop ? "checked" : ""}>${t("実行中のものも止める")}</label>
      <button data-bulk="resume">${t("再開")}</button>
      ${total > shown.length && allShown ? `<button id="pick-matching">${t("絞り込みに合う {n} 件をすべて選ぶ", { n: total })}</button>` : ""}
      <button id="pick-clear">${t("選択を解除")}</button>
    </div>` : "";
  const list = renderStates() + renderFilters() + bulk + (shown.length ? `<table${tableAttrs}>${colgroup}<thead><tr><th class="pick" data-col="pick"><input type="checkbox" id="pick-all" ${allShown ? "checked" : ""} aria-label="${t("表示中のジョブをすべて選ぶ")}"></th>${th("state", t("状態"), "state")}${th("name", t("ジョブ"), "name")}<th class="hide-sm" data-col="schedule">${t("スケジュール")}${grip("schedule")}</th>${th("next_run", t("次回"), "next")}${th("last_run", t("直近"), "recent")}<th class="hide-sm nowrap" data-col="last_ok">${t("最後の成功")}</th></tr></thead><tbody>${rows}</tbody></table>${pager}${byGroup && total > groupedLimit ? `<div class="desc" style="padding:10px 12px">${t("{limit} 件まで表示しています（全 {n} 件）。タグやグループで絞り込んでください。", { limit: groupedLimit, n: total })}</div>` : ""}`
    : filtering ? `<div class="empty">${t("条件に合うジョブはありません。")}<br><button class="chip" id="clear-filters">${t("絞り込みを外す")}</button></div>`
    : stateFilter ? `<div class="empty">${t("{state}のジョブはありません。", { state: esc(stateLabel[stateFilter] || stateFilter) })}<br><button class="chip" data-state="">${t("すべてを表示")}</button></div>`
    : all ? `<div class="empty">${t("完了したジョブだけです。上の「完了も表示」で表示できます。")}</div>`
    : `<div class="empty">${t("ジョブはまだありません。<br>Claude に定期タスクを頼むと、ここに表示されます。")}</div>`);

  if (view === "cjob" || view === "cstate") $app.innerHTML = renderCompactPage();
  else $app.innerHTML = `
    <header>
      ${brand()}
      <nav class="tabs" aria-label="${t("ページ")}">
        <a href="#overview" class="${view === "overview" ? "on" : ""}" ${view === "overview" ? 'aria-current="page"' : ""}>${t("概要")}</a>
        <a href="#jobs" class="${view === "jobs" ? "on" : ""}" ${view === "jobs" ? 'aria-current="page"' : ""}>${t("ジョブ")}${attention ? ` <b class="tab-alert" title="${esc([failing && `${stateLabel.failing} ${failing}`, count("blocked") && `${stateLabel.blocked} ${count("blocked")}`].filter(Boolean).join(" · "))}">${attention}</b>` : ""}</a>
        <a href="#queue" class="${view === "queue" ? "on" : ""}" ${view === "queue" ? 'aria-current="page"' : ""}>${t("待ち行列")}${queuedRuns ? ` <b>${queuedRuns}</b>` : ""}</a>
        <a href="#timeline" class="${view === "timeline" ? "on" : ""}" ${view === "timeline" ? 'aria-current="page"' : ""}>${t("タイムライン")}</a>
      </nav>
      ${unread.length ? `<button id="events-btn" class="events-btn" aria-expanded="${showEvents}">${t("未確認のお知らせ")} <b>${unread.length}</b></button>` : ""}
      <div class="updated">${lastError ? `<span class="error">${t("更新失敗: ")}${esc(lastError)}</span>` : t("更新 ") + new Date().toLocaleTimeString(locale(), { timeZone: tz, hourCycle: "h23" })}<span class="tz" title="${t("acron のタイムゾーン。時刻はすべてこのタイムゾーンで表示します")}">${esc(tz || t("システムのローカル時刻"))}</span></div>
      <button id="lang" class="logout" title="${t("表示の言語を切り替えます（このブラウザーに覚えます）")}">${uiLang === "en" ? "日本語" : "English"}</button>
      ${viewerBadge()}
      ${viewer?.kind === "user" && !viewer.session ? "" : `<button id="logout" class="logout" title="${t("このブラウザーのログインを終えます。すべてのブラウザーのログインを終えるには acron ui -logout")}">${t("ログアウト")}</button>`}
    </header>
    ${showEvents && unread.length ? `<section class="events" aria-label="${t("未確認のお知らせ")}">
      <table><tbody>${unread.slice().reverse().map(e => `<tr>
        <td class="nowrap muted">${fmtTime(e.at)}</td>
        <td>${e.job ? `<button class="link" data-open="${esc(e.job)}">${esc(e.job)}</button>` : `<span class="muted">acron</span>`}</td>
        <td class="${eventClass(e)}">${esc(e.text)}${e.error && e.kind !== "blocked" && e.kind !== "slow" ? `<div class="desc">${esc(firstLine(e.error))}</div>` : ""}</td>
      </tr>`).join("")}</tbody></table>
      <div class="actions" style="padding:0 12px 10px"><button id="events-ack" class="primary">${t("確認済みにする")}</button><button id="events-close">${t("閉じる")}</button></div>
    </section>` : ""}
    ${daemonWarnings.filter(w => w.kind === "scheduler_stalled").map(w => `<section class="file-errors" role="alert">
      ${t("<b>スケジューラが止まっています。</b>ジョブは起動しません。<code>acron restart</code> で再起動してください。")}<div class="desc">${esc(w.message)}</div>
    </section>`).join("")}
    ${daemonWarnings.some(w => w.kind === "mcp_over_tcp") ? `<section class="file-errors" role="alert">
      ${t("<b>古い版の MCP の登録が使われています。</b>Claude Code がトークンを TCP のアドレスに送っています。<code>acron mcp -add</code> をもう一度実行し、ソケットを使う登録に置き換えてください。既定の設定（<code>CLAUDE_CONFIG_DIR</code> なし、<code>~/.claude.json</code>）と、使っている <code>CLAUDE_CONFIG_DIR</code> ごとに 1 回ずつです（<code>CLAUDE_CONFIG_DIR=~/.claude</code> は既定とは別の設定になります）。")}
    </section>` : ""}
    ${view === "jobs" ? renderBlockedAlert() : ""}
    ${fileErrors.length ? `<section class="file-errors" role="alert">
      ${t("<b>使えないジョブファイルが {n} 件あります。</b>以前に読めたジョブは、最後に読めた定義のまま動きます。", { n: fileErrors.length })}
      <ul>${fileErrors.map(e => `<li><code>${esc(e.file)}</code>: ${esc(e.error)}</li>`).join("")}</ul>
    </section>` : ""}
    ${view === "queue" ? renderQueuePage() : view === "timeline" ? renderTimelinePage() : view === "overview" ? renderOverview() : `<main class="${detail ? "has-detail" : ""}">
      <div class="col"><section class="panel">${list}</section></div>
      ${detail ? renderDetail() : ""}
    </main>`}`;
  $app.querySelectorAll("tbody tr[data-name]").forEach(tr => tr.onclick = () => select(tr.dataset.name));
  $app.querySelectorAll("[data-back]").forEach(b => b.onclick = goBack);
  $app.querySelectorAll("[data-browser]").forEach(b => b.onclick = () => openBrowser(browserHash()));
  // In the overview: a count lists the jobs in that state (the waiting runs:
  // the queue), and its buttons act as on the summary page.
  $app.querySelectorAll("[data-ostate]").forEach(b => b.onclick = () => {
    const st = b.dataset.ostate;
    if (st === "queued") { location.hash = "#queue"; return; }
    stateFilter = st; tagFilter = []; groupFilter = null; page = 0; saveFilters();
    location.hash = "#jobs";
  });
  $app.querySelectorAll("[data-cact]").forEach(b => b.onclick = () => compactAct(b.dataset.cact, b.dataset.cname));
  const oack = view === "overview" && document.getElementById("c-ack");
  if (oack) oack.onclick = async () => {
    eventsSeen = unreadLast;
    try { localStorage.setItem("acron.eventsSeen", String(eventsSeen)); } catch {}
    await refresh();
  };
  if (view === "cstate") $app.querySelectorAll("[data-cjob]").forEach(el => el.onclick = () => go("#job/" + encodeURIComponent(el.dataset.cjob)));
  const lb = document.getElementById("lang");
  if (lb) lb.onclick = () => {
    chosenLang = uiLang === "en" ? "ja" : "en";
    try { localStorage.setItem("acron.lang", chosenLang); } catch {}
    setLang(chosenLang); render();
  };
  const lo = document.getElementById("logout");
  if (lo) lo.onclick = async () => {
    try { await api("/logout", { method: "POST" }); } catch {}
    renderLogin();
  };
  const eb = document.getElementById("events-btn");
  if (eb) eb.onclick = () => { showEvents = !showEvents; render(); };
  const ec = document.getElementById("events-close");
  if (ec) ec.onclick = () => { showEvents = false; render(); };
  const ea = document.getElementById("events-ack");
  if (ea) ea.onclick = async () => {
    eventsSeen = unreadLast; // kept for this page even where the browser keeps nothing
    try { localStorage.setItem("acron.eventsSeen", String(eventsSeen)); } catch {}
    showEvents = false; await refresh();
  };
  $app.querySelectorAll("button[data-open]").forEach(b => b.onclick = () => select(b.dataset.open));
  $app.querySelectorAll("[data-unfold]").forEach(b => b.onclick = e => {
    e.stopPropagation();
    const k = b.dataset.unfold;
    unfolded.has(k) ? unfolded.delete(k) : unfolded.add(k);
    render();
  });
  $app.querySelectorAll("details[data-fold]").forEach(d => d.ontoggle = () => {
    const k = d.dataset.fold;
    if (d.open === (opened[k] ?? wide())) return;
    opened[k] = d.open;
    try { localStorage.setItem(`acron.${k}Open`, d.open ? "1" : "0"); } catch {}
  });
  const jobsTable = $app.querySelector("table.jobs");
  if (jobsTable) bindColumns(jobsTable);
  const close = $app.querySelector("[data-close-detail]");
  if (close) close.onclick = closeDetail;
  $app.querySelectorAll("button[data-job][data-run]").forEach(b => b.onclick = async e => {
    e.stopPropagation(); // not the selection of the row alone
    if (selected !== b.dataset.job) { selected = b.dataset.job; logRun = Number(b.dataset.run); await loadDetail(false); render(); }
    else showLog(Number(b.dataset.run));
  });
  $app.querySelectorAll("input[data-pick]").forEach(c => {
    c.onclick = e => e.stopPropagation(); // not a selection of the row
    c.onchange = () => { c.checked ? checked.add(c.dataset.pick) : checked.delete(c.dataset.pick); render(); };
  });
  const pa = document.getElementById("pick-all");
  if (pa) pa.onchange = () => { shown.forEach(j => pa.checked ? checked.add(j.name) : checked.delete(j.name)); render(); };
  const pm = document.getElementById("pick-matching");
  if (pm) pm.onclick = pickAllMatching;
  const pc = document.getElementById("pick-clear");
  if (pc) pc.onclick = () => { checked.clear(); render(); };
  const bs = document.getElementById("bulk-stop");
  if (bs) bs.onchange = () => { bulkStop = bs.checked; };
  $app.querySelectorAll("button[data-bulk]").forEach(b => b.onclick = () => bulkAct(b.dataset.bulk));
  $app.querySelectorAll("[data-tag]").forEach(b => b.onclick = () => {
    const t = b.dataset.tag;
    tagFilter = tagFilter.includes(t) ? tagFilter.filter(x => x !== t) : [...tagFilter, t];
    page = 0; saveFilters(); refresh();
  });
  // In the queue: a job opens on the jobs page, a group lists its jobs there.
  $app.querySelectorAll("[data-qjob]").forEach(el => el.onclick = e => {
    e.stopPropagation();
    location.hash = "#jobs/" + encodeURIComponent(el.dataset.qjob);
  });
  $app.querySelectorAll("button[data-tl-hours]").forEach(b => b.onclick = () => {
    timelineHours = Number(b.dataset.tlHours);
    try { localStorage.setItem("acron.timelineHours", String(timelineHours)); } catch {}
    // Another span, another order: not the one of the span before.
    timelineOrder = [];
    refresh();
  });
  $app.querySelectorAll("button[data-tl-all]").forEach(b => b.onclick = () => {
    timelineAll = !timelineAll;
    try { localStorage.setItem("acron.timelineAll", timelineAll ? "1" : "0"); } catch {}
    render();
  });
  $app.querySelectorAll("[data-qgroup]").forEach(el => el.onclick = () => {
    groupFilter = el.dataset.qgroup; page = 0; saveFilters();
    location.hash = "#jobs";
  });
  tick();
  $app.querySelectorAll("button[data-state]").forEach(b => b.onclick = () => {
    const st = b.dataset.state || null;
    stateFilter = stateFilter === st ? null : st; page = 0; saveFilters();
    refresh();
  });
  const cf = document.getElementById("clear-filters");
  if (cf) cf.onclick = () => { tagFilter = []; groupFilter = null; stateFilter = null; page = 0; saveFilters(); refresh(); };
  const cg = document.getElementById("clear-group");
  if (cg) cg.onclick = () => { groupFilter = null; page = 0; saveFilters(); refresh(); };
  $app.querySelectorAll("button[data-fold]").forEach(b => b.onclick = () => {
    const k = b.dataset.fold;
    folded.has(k) ? folded.delete(k) : folded.add(k);
    saveFolded(); render();
  });
  const bg = document.getElementById("by-group");
  if (bg) bg.onchange = () => { byGroup = bg.checked; page = 0; saveFilters(); refresh(); };
  $app.querySelectorAll("tr[data-run]").forEach(tr => tr.onclick = e => { e.stopPropagation(); showLog(Number(tr.dataset.run)); });
  $app.querySelectorAll("button[data-act]").forEach(b => b.onclick = () => act(b.dataset.act));
  const sni = document.getElementById("show-no-items");
  if (sni) sni.onchange = () => { showNoItems = sni.checked; render(); };
  $app.querySelectorAll("button[data-run-filter]").forEach(b => b.onclick = async () => {
    runFilter = b.dataset.runFilter; runsShown = 30;
    await loadDetail(false); render();
  });
  const rm = document.getElementById("runs-more");
  if (rm) rm.onclick = async () => { runsShown += 30; await loadDetail(false); render(); };
  $app.querySelectorAll("button[data-rerun]").forEach(b => b.onclick = () => rerun(Number(b.dataset.rerun)));
  $app.querySelectorAll("button[data-reset-items]").forEach(b => b.onclick = () => resetItems(b.dataset.resetItems));
  if (editing) bindEdit();
  const sd = document.getElementById("show-done");
  if (sd) sd.onchange = () => {
    showDone = sd.checked; page = 0;
    try { localStorage.setItem("acron.showDone", showDone ? "1" : "0"); } catch {}
    refresh();
  };
  $app.querySelectorAll("th[data-sort]").forEach(h => h.onclick = () => {
    const key = h.dataset.sort;
    // The first click sorts in the natural order; clicking again reverses it.
    sort = sort.key === key ? { key, desc: !(sort.desc ?? naturalDesc[key]) } : { key, desc: null };
    page = 0;
    try { localStorage.setItem("acron.sort", JSON.stringify(sort)); } catch {}
    refresh();
  });
  $app.querySelectorAll("button[data-page]").forEach(b => b.onclick = async () => {
    page += Number(b.dataset.page);
    await refresh();
    document.querySelector("main")?.scrollIntoView({ behavior: "smooth" });
  });
}

// The names of the operations of the audit, as the dashboard calls them.
const auditLabel = translated({ create_job: "作成", update_job: "編集", delete_job: "削除", run_job: "今すぐ実行", rerun_job: "やり直し",
  pause_job: "一時停止", resume_job: "再開", cancel_job: "止める・取り消す", dry_run_job: "試しに実行", reset_items: "項目を戻す",
  acknowledge_job: "対応済みにする", unacknowledge_job: "対応済みを取り消す" });
// whoLabel tells who did an operation of the audit.
const whoLabel = e => e.kind === "user" ? e.name : e.kind === "key" ? t("API キー {name}", { name: e.name })
  : e.kind === "socket" ? t("このマシン（CLI）") : e.kind === "session" ? t("ダッシュボード（acron ui）") : e.kind === "token" ? t("トークン") : e.name;

// renderAudit shows who changed or ran the job lately (the audit).
function renderAudit() {
  if (!detailAudit.length) return "";
  return `<h3>${t("操作の記録")} <span class="muted">${t("直近 {n} 件", { n: detailAudit.length })}</span></h3>
    <table class="audit"><tbody>${detailAudit.map(e => `<tr>
      <td class="nowrap muted">${fmtTime(e.at)}</td>
      <td>${esc(whoLabel(e))}</td>
      <td>${esc(auditLabel[e.action] || e.action)}${e.status >= 400 ? ` <span class="error">${e.status === 403 ? t("（権限がなく断られた）") : `(${e.status})`}</span>` : ""}</td>
    </tr>`).join("")}</tbody></table>`;
}

function renderDetail() {
  if (editing) return renderEdit();
  const j = detail.job;
  const noItems = detail.runs.filter(r => r.status === "no_items").length;
  const runs = detail.runs.filter(r => showNoItems || runFilter || r.status !== "no_items").map(r => `
    <tr data-run="${r.id}" class="${r.id === logRun ? "selected" : ""}" style="cursor:pointer">
      <td class="mono nowrap">#${r.id}${copyBtn(runRef(j.name, r.id), t("ジョブ名と実行 ID をコピー"))}</td><td>${fmtTime(r.started_at)}${r.missed ? `<div class="desc">${esc(missedNote(r))}</div>` : ""}</td>
      <td class="st-${r.status}">${statusLabel[r.status]}${r.exit_code != null && !["success", "stopped", "denied"].includes(r.status) ? ` (${r.exit_code})` : ""}</td>
      <td>${r.status === "queued" ? t("待機 ") : ""}${dur(r.duration_sec)}${runningNote(r, detail.job.usual_duration)}${r.duration_note ? `<div class="desc error" title="${r.duration_note === "long" ? t("10 回に 9 回が収まる長さの 2 倍（と 5 分）を超えました") : t("ふだんの 10 分の 1 未満で終わりました。何もせずに終わったのかもしれません")}">${r.duration_note === "long" ? t("ふだんより長い") : t("ふだんより短い")}</div>` : ""}${r.items ? `<div class="desc">${t("項目 {n}", { n: r.items })}</div>` : ""}${r.cost_usd != null ? `<div class="desc">$${r.cost_usd.toFixed(3)}${r.num_turns ? ` · ${t("{n} ターン", { n: r.num_turns })}` : ""}</div>` : ""}</td><td class="muted">${triggerLabel[r.trigger]}${r.attempt > 1 ? ` ${t("{n}回目", { n: r.attempt })}` : ""}${r.not_before ? `<div class="desc">${t("{at} から", { at: fmtTime(r.not_before) })}</div>` : ""}${r.rerun_of ? `<div class="desc">${t("#{id} の入力で", { id: r.rerun_of })}</div>` : ""}</td>
    </tr>${r.status !== "denied" && r.denied_calls?.length ? `<tr><td></td><td colspan="4" class="desc warn">${t("拒否されたツール: {tools}（使わせるなら allowed_tools に、使わせないなら disallowed_tools に）", { tools: esc(r.denied_calls.join(", ")) })}</td></tr>` : ""}${r.error ? `<tr><td></td><td colspan="4" class="desc ${r.status === "stopped" || r.status === "skipped" ? "" : "error"}">${r.status === "denied" ? t("拒否されたツール: {tools}（allowed_tools に足すか、プロンプトを見直す）", { tools: esc((r.denied_calls?.length ? r.denied_calls : r.denied_tools || []).join(", ")) }) : esc(r.error)}${r.error_kind ? `<span class="muted">${paren(errorKindLabel[r.error_kind])}</span>` : ""}</td></tr>` : ""}`).join("");
  return `<section class="panel detail">
    ${view === "jobs" ? `<button class="close" data-close-detail aria-label="${t("詳細を閉じる")}" title="${t("詳細を閉じる（Esc）")}">×</button>` : ""}
    <h2>${esc(j.name)}${copyBtn(j.name, t("ジョブ名をコピー"))}</h2>${j.description ? `<div class="muted">${esc(j.description)}</div>` : ""}
    ${(j.warnings || []).map(w => `<div class="desc error">⚠ ${esc(w)}</div>`).join("")}
    ${j.file_error ? `<div class="desc error">${t("ジョブファイルを使えません（最後に読めた定義で動いています）: ")}${esc(j.file_error)}</div>` : ""}
    <div class="actions">
      <button data-act="run">${t("今すぐ実行")}</button>
      ${j.state === "failing" && !j.acknowledged && ackForm !== j.name ? `<button data-act="ack">${t("対応済みにする")}</button>` : ""}
      <button data-act="dry-run" title="${t("本処理は動かさず、待つかどうか、事前チェックが見つけるもの、渡す入力を確かめます")}">${t("試しに実行")}</button>
      ${j.groups?.length && j.state !== "running" ? `<button data-act="force">${t("制限を無視して実行")}</button>` : ""}
      ${j.state === "running" ? `<button data-act="cancel">${t("実行を止める")}</button>` : ""}
      ${j.state === "queued" ? `<button data-act="cancel">${t("待機を取り消す")}</button>` : ""}
      ${j.enabled ? `<button data-act="pause">${t("一時停止")}</button>` : oncePassed(j) ? "" : `<button data-act="resume">${t("再開")}</button>`}
      ${j.state === "running" && j.interruptible ? `<button data-act="pause-stop">${t("一時停止して実行も止める")}</button>` : ""}
      <button data-act="edit">${t("編集")}</button>
      <button data-act="delete" class="danger">${t("削除")}</button>
    </div>
    ${ackForm === j.name ? ackFormOf(j.name) : ""}
    ${j.acknowledged ? `<div class="desc ack-note">${esc(ackText(j.acknowledged))} <button class="link" data-act="unack">${t("対応済みを取り消す")}</button></div>` : ""}
    ${dryResult && dryResult.job === j.name ? renderDryRun(dryResult.res) : ""}
    <dl>
      <dt>${t("スケジュール")}</dt><dd>${esc(j.schedule_text)}<div class="desc mono">${j.schedule_source ? t("ファイルの記述: ") + esc(j.schedule_source) : esc(scheduleFields(j.schedule))}</div>${oncePassed(j) ? `<div class="desc">${t("1回だけのジョブです。予定の時刻を過ぎました。「今すぐ実行」でやり直せます")}</div>` : ""}</dd>
      <dt>${t("次回")}</dt><dd>${j.next_run_at ? fmtTime(j.next_run_at) + paren(rel(j.next_run_at)) : "—"}${(j.next_runs || []).length > 1 ? `<div class="desc">${t("その後: ")}${j.next_runs.slice(1).map(fmtTime).join(t("、"))}</div>` : ""}</dd>
      ${j.deadline ? `<dt>${t("期限")}</dt><dd>${fmtTime(j.deadline) + paren(rel(j.deadline))}${j.state === "overdue" ? `<div class="desc error">${t("期限を過ぎています。起動できしだい、ほかのジョブより先に起動します")}</div>` : `<div class="desc">${t("この時刻までに次の実行を起動します")}</div>`}</dd>` : ""}
      ${j.queue_reason ? `<dt>${t("待機中")}</dt><dd class="${j.state === "blocked" ? "error" : "queue-reason"}">${esc(j.queue_reason)}${j.state === "blocked" ? `<div class="desc">${esc(blockedFix(j.queue_wait))}</div>` : ""}${j.queue_deadline && j.schedule.type !== "within" ? `<div class="desc">${t("{at} までに起動しなければスキップ（max_wait）", { at: fmtTime(j.queue_deadline) })}</div>` : ""}</dd>` : ""}
      ${j.tags?.length ? `<dt>${t("タグ")}</dt><dd>${tagsOf(j)}</dd>` : ""}
      <dt>${t("グループ")}</dt><dd>${j.groups?.length ? `${j.groups.map(esc).join(", ")}${j.weight > 1 ? paren(`slot ${j.weight}`) : ""}` : "—"}</dd>
      <dt>${t("最後の成功")}</dt><dd>${j.last_success ? `<button class="last-ok" data-job="${esc(j.name)}" data-run="${j.last_success.id}">${fmtTime(j.last_success.started_at) + paren(`${rel(j.last_success.started_at)}${t("、")}#${j.last_success.id}`)}</button>` : t("まだありません")}${j.consecutive_failures ? `<div class="desc error">${t(j.last_success ? "そのあと {n} 回連続で失敗" : "これまで {n} 回連続で失敗", { n: j.consecutive_failures })}</div>` : ""}</dd>
      ${detail.job.usual_duration ? `<dt>${t("ふだんの実行時間")}</dt><dd>${detail.job.usual_duration.tentative
        ? `<span class="muted">${t("{d}ほど（参考値）", { d: dur(detail.job.usual_duration.median_seconds) })}</span><div class="desc">${t("成功した {n} 回から。成功が 10 回たまるまでは参考値で、ふだんより長くても知らせません", { n: detail.job.usual_duration.runs })}</div>`
        : `${t("{d}ほど", { d: dur(detail.job.usual_duration.median_seconds) })}<div class="desc">${t("10 回に 9 回は {d} 以内（直近の成功した {n} 回から。待ち行列で待った時間は含めない）", { d: dur(detail.job.usual_duration.p90_seconds), n: detail.job.usual_duration.runs })}</div>`}</dd>` : ""}
    </dl>
    <details class="fold" data-fold="settings" ${(opened.settings ?? wide()) ? "open" : ""}><summary>${t("設定")}</summary>
    <dl>
      <dt>${t("作業ディレクトリ")}</dt><dd class="mono">${esc(j.workdir)}</dd>
      ${j.kind === "prompt" ? `<dt>${t("ツール")}</dt><dd>
        <div><span class="muted">${t("確認なしで使える（allowed_tools）:")}</span> <span class="mono">${foldList(j.name + ":allowed", j.allowed_tools, "—")}</span></div>
        <div><span class="muted">${t("使えない（disallowed_tools）:")}</span> <span class="mono">${foldList(j.name + ":disallowed", j.disallowed_tools, "—")}</span></div>
        <div><span class="muted">${t("組み込みツール（tools）:")}</span> <span class="mono">${j.default_tools ? t("既定") : foldList(j.name + ":tools", j.tools, t("なし（MCP だけ）"))}</span></div></dd>
      <dt>${t("サンドボックス")}</dt><dd>${sandboxText(j.sandbox)}</dd>
      <dt>${t("ツールの拒否")}</dt><dd>${j.on_denied === "fail" ? t("実行を失敗にする（on_denied: fail）") : t("claude の応答どおりに実行を終え、拒否された呼び出しを記録してお知らせする")}</dd>
      <dt>${t("モデル")}</dt><dd>${j.model ? `<span class="mono">${esc(j.model)}</span>` : t("既定")}${j.permission_mode ? `<div class="desc">permission mode: <span class="mono">${esc(j.permission_mode)}</span></div>` : ""}</dd>` : ""}
      ${j.max_wait ? `<dt>${t("待ちの上限")}</dt><dd>${esc(j.max_wait)}</dd>` : ""}
      ${j.check ? `<dt>${t("事前チェック")}</dt><dd class="mono">${esc(j.check.command)}<div class="desc">${t(j.check.mode === "per_item" ? "新しい項目があるときだけ、1 回に {n} 件まで、項目ごとに 1 回ずつ実行" : "新しい項目があるときだけ、1 回に {n} 件までまとめて実行", { n: j.check.max_items })}${j.check.dedupe ? t("。済みの項目は {days} 日覚え、{n} 回失敗した項目は止める", { days: j.check.dedupe_ttl_days, n: j.check.max_item_attempts }) : ""}</div></dd>` : ""}
      ${j.blackout?.length ? `<dt>${t("起動しない時間帯")}</dt><dd>${j.blackout.map(esc).join(t("、"))}${j.schedule.timezone ? paren(esc(j.schedule.timezone)) : ""}<div class="desc">${t("この間に来た実行は、終わるまで待ちます。グループの時間帯も効きます")}</div></dd>` : ""}
      ${j.usage ? `<dt>${t("起動回数")}</dt><dd>${t("24 時間で {day} 回、7 日で {week} 回", { day: j.usage.runs_24h, week: j.usage.runs_7d })}${j.usage.cost_usd_7d ? `<div class="desc">${t("費用 24 時間 {day}、7 日 {week}", { day: "$" + j.usage.cost_usd_24h.toFixed(2), week: "$" + j.usage.cost_usd_7d.toFixed(2) })}</div>` : ""}</dd>` : ""}
      <dt>${t("タイムアウト")}</dt><dd>${t("{n}分", { n: j.timeout_minutes })}</dd>
      <dt>${t("実行中の停止")}</dt><dd>${j.interruptible ? t("一時停止で止められる") : t("一時停止では止めない")}<div class="desc">${t("止めるときは SIGTERM のあと {d} 待って SIGKILL", { d: esc(j.stop_grace || "10s") })}</div></dd>
      <dt>${t("履歴")}</dt><dd>${t("{n} 件まで残す", { n: j.history ?? defaultHistory })}${j.history ? "" : t("（acron の既定）")}<div class="desc">${t("最後の成功と、連続した失敗の最初の実行は、それより古くても残します")}</div>${(j.history_days ?? defaultHistoryDays) ? `<div class="desc">${t("それより古い実行も {d} 日間は、出力と入力を消して記録だけを残します（history_days）", { d: j.history_days ?? defaultHistoryDays })}${j.history_days ? "" : t("（acron の既定）")}</div>` : ""}</dd>
      <dt>${t("再試行")}</dt><dd>${j.retry ? `${t("失敗したら最大 {n} 回まで（{d} から倍々に待つ）", { n: j.retry.max_attempts, d: esc(j.retry.backoff) })}<div class="desc">${t("対象: {on}。知らせるのは最後の実行だけ", { on: (j.retry.on || []).map(o => statusLabel[o] || o).join(t("、")) })}</div>` : t("しない")}</dd>
      <dt>${t("振替")}</dt><dd>${j.catch_up === "once" ? t("復帰時に1回実行") : t("スキップ")}</dd>
      <dt>${t("お知らせ")}</dt><dd>${j.notify === false ? t("失敗を知らせない") : (j.notify_on || []).length
        ? t("失敗のほか、{on}も知らせる", { on: j.notify_on.length > 1 ? t("始まったときと終わったとき") : t(notifyOnLabel[j.notify_on[0]] || j.notify_on[0]) })
        : t("失敗を知らせる")}</dd>
    </dl>
    </details>
    <h3>${t("実行履歴")} <span class="muted">${t("{n} 回", { n: runsTotal })}${runFilter ? paren(t(runFilters[runFilter].label)) : ""}</span></h3>
    <div class="filters run-filters" role="group" aria-label="${t("実行を状態で絞り込む")}">${Object.entries(runFilters).map(([k, f]) =>
      `<button class="chip ${runFilter === k ? "on" : ""}" data-run-filter="${k}" aria-pressed="${runFilter === k}">${t(f.label)}</button>`).join("")}</div>
    ${noItems && !runFilter ? `<label class="toggle desc"><input type="checkbox" id="show-no-items" ${showNoItems ? "checked" : ""}>${t("対象のなかった実行 {n} 件も表示", { n: noItems })}</label>` : ""}
    ${detail.runs.length ? `<table class="runs"><tbody>${runs}</tbody></table>` : `<div class="muted">${runFilter ? t("この状態の実行は残っていません") : t("まだ実行されていません")}</div>`}
    ${runsMore ? `<div class="actions"><button id="runs-more">${t("もっと見る（{shown} / {n} 回）", { shown: detail.runs.length, n: runsTotal })}</button></div>` : ""}
    ${detail.runs.length && !runsMore ? `<div class="desc">${(j.history_days ?? defaultHistoryDays) ? t("残っている実行はここまでです。ジョブは直近 {n} 回と、最後の成功、連続した失敗の最初の実行を残し、それより古い実行は {d} 日間だけ記録を残して、そのあと消します。", { n: j.history ?? defaultHistory, d: j.history_days ?? defaultHistoryDays }) : t("残っている実行はここまでです。ジョブは直近 {n} 回と、最後の成功、連続した失敗の最初の実行を残し、それより古い実行は消します。", { n: j.history ?? defaultHistory })}</div>` : ""}
    ${logRun !== null ? renderLog() : ""}
    <details class="fold" data-fold="body" ${(opened.body ?? wide()) ? "open" : ""}><summary>${j.kind === "prompt" ? t("プロンプト") : t("コマンド")} <span class="muted">${t("{n} 行", { n: (j.kind === "prompt" ? j.prompt : j.command).split("\n").length })}</span></summary>
    ${foldPre(j.name + ":body", j.kind === "prompt" ? j.prompt : j.command)}
    </details>
    ${detailItems ? renderItems() : ""}
    ${renderAudit()}
  </section>`;
}

const itemLabel = translated({ done: "済み", failed: "失敗", dead: "止めた" });
const dryLabel = translated({ new: "対象", later: "次の実行", done: "済み", dead: "止めた" });

// renderDryRun shows what a run would do now.
function renderDryRun(d) {
  const c = d.check;
  return `<div class="panel dry" style="margin:12px 0;padding:12px">
    <h3 style="margin-top:0">${t("試しに実行した結果")} <button data-act="dry-close">${t("閉じる")}</button></h3>
    <div>${d.wait_reason ? t("今起動すると待ちます: ") + esc(d.wait_reason) : t("今起動すると、すぐ動きます")}</div>
    ${c ? `<div class="desc mono">${t("事前チェック: ")}${esc(c.command)}</div>
      ${c.error ? `<div class="error">${t("チェックが失敗しました: ")}${esc(c.error)}</div>` : ""}
      ${c.log?.trim() ? `<pre>${esc(c.log)}</pre>` : ""}
      ${c.items.length ? `<table class="runs"><tbody>${c.items.map(it => `<tr><td class="${it.status === "new" ? "st-success" : "muted"}">${dryLabel[it.status]}</td><td class="mono">${esc(it.line)}</td></tr>`).join("")}</tbody></table>` : (c.error ? "" : `<div class="muted">${t("項目はありません")}</div>`)}` : ""}
    <div style="margin-top:8px">${d.would_run ? (d.processes > 1 ? t("本処理が項目ごとに {n} 回動きます（下は 1 回目に渡すもの）", { n: d.processes }) : t("本処理が動きます")) : t("本処理は動きません（対象がないか、チェックが失敗）")}</div>
    ${d.would_run ? `${d.error ? `<div class="error">${esc(d.error)}</div>` : ""}
      ${d.args?.length ? `<div class="desc mono">${esc(d.args.join(" "))}</div>` : ""}
      <div class="desc mono">workdir: ${esc(d.workdir)} · timeout: ${d.timeout_minutes}m${(d.env || []).map(e => ` · ${esc(e)}`).join("")}</div>
      ${d.stdin ? `<details open><summary class="desc">${t("渡す入力")}</summary><pre>${esc(d.stdin)}</pre></details>` : ""}` : ""}
  </div>`;
}

// renderItems shows the items the runs of the job took.
function renderItems() {
  const dead = detailItems.filter(it => it.status === "dead").length;
  return `<h3>${t("項目 {n}", { n: detailItems.length })}${dead ? ` <button data-reset-items="dead">${t("止めた {n} 件を戻す", { n: dead })}</button>` : ""}</h3>
    ${detailItems.length ? `<table class="runs"><tbody>${detailItems.slice(0, 30).map(it => `<tr><td class="mono">${esc(it.key)}</td>
      <td class="${it.status === "done" ? "st-success" : "st-failed"}">${itemLabel[it.status]}${it.attempts ? t("（失敗 {n}）", { n: it.attempts }) : ""}</td>
      <td>${fmtTime(it.updated_at)}</td><td class="muted">${it.run ? `#${it.run}` : ""}</td></tr>`).join("")}</tbody></table>` : `<div class="muted">${t("まだありません")}</div>`}`;
}

async function resetItems(status) {
  if (!confirm(status === "dead" ? t("止めた項目を戻します。次のチェックで、また対象になります。") : t("項目を忘れます。"))) return;
  try {
    await api(`/api/jobs/${encodeURIComponent(selected)}/items/reset`, { method: "POST", body: JSON.stringify({ status }) });
  } catch (e) { alert(e.message); }
  await refresh();
}

// missedNote tells what a late run stands for: the times of the schedule
// missed while the machine slept or the daemon was stopped.
function missedNote(r) {
  return r.missed > 1
    ? t("{since} から {n} 回分の振替", { n: r.missed, since: fmtTime(r.missed_since) })
    : t("{since} の予定の振替", { since: fmtTime(r.missed_since) });
}

// eventClass is the color of the text of an event: red for trouble, green
// for good news, none for missed times.
function eventClass(e) {
  if (["failed", "still_failing", "blocked", "slow", "file_error"].includes(e.kind)) return "error";
  return e.kind === "missed" || e.kind === "denied" ? "" : "ok-text";
}

// renderLog shows the output of the selected run, what it ran, and a button
// to run it again with that input.
function renderLog() {
  const r = detail.runs.find(x => x.id === logRun);
  const done = r && !["queued", "pending", "running"].includes(r.status);
  const body = logInput && (logInput.kind === "prompt" ? logInput.prompt : logInput.command);
  const changed = logInput && body !== (detail.job.kind === "prompt" ? detail.job.prompt : detail.job.command);
  return `<h3>${t("出力 #{id}", { id: logRun })}${copyBtn(runRef(detail.job.name, logRun), t("ジョブ名と実行 ID をコピー"))}${done && r.input_saved ? ` <button data-rerun="${logRun}" title="${t("この実行のプロンプト（コマンド）、作業ディレクトリ、ツール、モデルで、もう一度実行します")}">${t("この実行の入力でやり直す")}</button>` : ""}</h3>
    ${r?.missed ? `<div class="desc queue-reason">${esc(missedNote(r))}</div>` : ""}
    ${r?.output_pruned ? `<div class="desc queue-reason">${t("この実行は履歴の件数（history）より古いので、出力と入力は残していません。記録だけを history_days の日数のあいだ残します。")}</div>` : ""}
    ${r?.output_truncated ? `<div class="desc queue-reason">${t("出力が上限（config.yaml の log.max_size、既定 10MiB）を超えたので、始めと終わりだけを残し、間を省きました。")}</div>` : ""}
    ${logInput ? `<details><summary class="desc">${t("この実行の入力")}${changed ? t("（今の定義と違います）") : ""}</summary><pre>${esc(body)}</pre><div class="desc mono">workdir: ${esc(logInput.workdir)}${logInput.model ? ` · model: ${esc(logInput.model)}` : ""} · timeout: ${logInput.timeout_minutes}m</div></details>` : ""}
    <pre>${esc(logText)}</pre>`;
}

async function rerun(id) {
  try {
    const r = await api(`/api/jobs/${encodeURIComponent(selected)}/runs/${id}/rerun`, { method: "POST" });
    logRun = null;
    if (r?.status === "queued") alert(t("待ち行列で待っています。待っている理由は詳細の「待機中」に出ます。"));
  } catch (e) { alert(e.message); }
  await refresh();
}

// ---- Editing a job ----

const dayNames = [["mon", "月"], ["tue", "火"], ["wed", "水"], ["thu", "木"], ["fri", "金"], ["sat", "土"], ["sun", "日"]];
const scheduleTypes = [["every", "一定の間隔"], ["daily", "毎日"], ["weekdays", "平日（月〜金）"], ["weekly", "毎週（曜日を指定）"],
  ["monthly", "毎月（日を指定）"], ["once", "1回だけ"], ["cron", "cron 式"], ["within", "期限内に1回（時刻は任せる）"]];
// The fields of each type of schedule, as data-for lists.
const fieldsOf = { every: ["interval", "timezone"], daily: ["at", "timezone"], weekdays: ["at", "timezone"], weekly: ["days", "at", "timezone"],
  monthly: ["day", "at", "timezone"], once: ["once", "timezone"], cron: ["expr", "timezone"], within: ["within"] };

function startEdit() {
  editing = { name: selected, version: detail.job.version, error: null, saving: false, preview: null };
  render();
}

function renderEdit() {
  const j = detail.job, s = j.schedule, e = editing;
  const field = (name, html) => `<div data-for="${name}">${html}</div>`;
  const opt = (v, label, cur) => `<option value="${v}" ${v === cur ? "selected" : ""}>${t(label)}</option>`;
  return `<section class="panel detail">
    <h2>${t("{name} を編集", { name: esc(j.name) })}</h2>
    <div class="desc">${t("保存するとジョブファイル（{file}）に書きます。コメントと項目の順は残ります。", { file: esc(j.name) + ".yaml" })}</div>
    ${j.state === "queued" ? `<div class="desc queue-reason">${t("待っている実行が 1 件あります。保存すると、その実行も新しい定義で起動します。")}</div>` : ""}
    <form class="edit" id="edit-form" autocomplete="off">
      <label>${t("説明")}<input type="text" name="description" value="${esc(j.description)}"></label>
      <fieldset>
        <legend>${t("スケジュール")}</legend>
        ${j.schedule_source ? `<div class="desc">${t("ファイルでは <code>{src}</code> と書かれています。スケジュールを変えると、種類と項目の形で書き直します。", { src: esc(j.schedule_source) })}</div>` : ""}
        <div class="row">
          <label>${t("種類")}<select name="type">${scheduleTypes.map(([v, l]) => opt(v, l, s.type)).join("")}</select></label>
          ${field("interval", `<label>${t("間隔（30m、2h、1h30m）")}<input type="text" name="interval" value="${esc(s.interval)}" placeholder="30m"></label>`)}
          ${field("day", `<label>${t("日（1〜31）")}<input type="number" name="day" min="1" max="31" value="${esc(s.day)}"></label>`)}
          ${field("at", `<label>${t("時刻（カンマ区切り）")}<input type="text" name="at" value="${esc(s.type === "once" ? "" : (s.at || []).join(", "))}" placeholder="09:00, 18:00"></label>`)}
          ${field("once", `<label>${t("日時")}<input type="datetime-local" name="once" value="${esc(s.type === "once" ? s.at[0] : "")}"></label>`)}
          ${field("expr", `<label>${t("cron 式")}<input type="text" name="expr" class="mono" value="${esc(s.expr)}" placeholder="0 9 * * 1-5"></label>`)}
        </div>
        ${field("within", `<div class="row">
          <label>${t("期限（前回の成功からこの時間内に実行。1h など）")}<input type="text" name="within" value="${esc(s.within)}" placeholder="1h"></label>
          <label>${t("最短の間隔（空で期限の半分）")}<input type="text" name="min_interval" value="${esc(s.min_interval)}" placeholder="30m"></label>
          <label>${t("基準")}<select name="anchor">${opt("", "成功して終わった時刻", s.anchor || "")}${opt("start", "開始した時刻（失敗も含む）", s.anchor || "")}</select></label>
          <label>${t("失敗後のやり直し（空で 5m）")}<input type="text" name="retry_after" value="${esc(s.retry_after)}" placeholder="5m"></label>
        </div>`)}
        ${field("days", `<div class="days">${dayNames.map(([v, l]) => `<label><input type="checkbox" name="days" value="${v}" ${(s.days || []).includes(v) ? "checked" : ""}>${t(l)}</label>`).join("")}</div>`)}
        ${field("timezone", `<label>${t("タイムゾーン（省略すると acron のタイムゾーン）")}<input type="text" name="timezone" value="${esc(s.timezone)}" placeholder="Asia/Tokyo"></label>`)}
        <div class="preview" id="preview"></div>
      </fieldset>
      <label>${j.kind === "prompt" ? t("プロンプト") : t("コマンド")}<textarea name="body">${esc(j.kind === "prompt" ? j.prompt : j.command)}</textarea></label>
      <label>${t("作業ディレクトリ")}<input type="text" name="workdir" class="mono" value="${esc(j.workdir)}"></label>
      ${j.kind === "prompt" ? `
      <label>${t("確認なしで使ってよいツール（allowed_tools、1行に1つ。制限ではありません）")}<textarea name="allowed_tools" style="min-height:70px">${esc((j.allowed_tools || []).join("\n"))}</textarea></label>
      <label>${t("使えなくするツール（disallowed_tools、1行に1つ）")}<textarea name="disallowed_tools" style="min-height:50px">${esc((j.disallowed_tools || []).join("\n"))}</textarea></label>
      <label>${t("使える組み込みツールを絞る（tools、カンマ区切り。空で既定、- でなし）")}<input type="text" name="tools" class="mono" value="${j.default_tools ? "" : esc((j.tools || []).join(", ") || "-")}" placeholder="${t("既定")}"></label>
      <label class="toggle" style="color:var(--text);font-size:13px"><input type="checkbox" name="on_denied_fail" ${j.on_denied === "fail" ? "checked" : ""}>${t("ツールが拒否されたら、実行を失敗にする（on_denied: fail）。外すと、claude の応答どおりに実行を終え、拒否された呼び出しを記録してお知らせします")}</label>
      <fieldset class="sandbox"><legend><label class="toggle" style="color:var(--text);font-size:13px;padding-bottom:0"><input type="checkbox" name="sandbox" ${j.sandbox ? "checked" : ""}>${t("サンドボックスで動かす（Bash のコマンドの読み書きとつなぐ先を絞る）")}</label></legend>
        <label>${t("読んでよいホームの下の場所（read、1行に1つ。作業ディレクトリは常に）")}<textarea name="sandbox_read" class="mono" style="min-height:40px" placeholder="~/.gitconfig">${esc((j.sandbox?.read || []).join("\n"))}</textarea></label>
        <label>${t("書いてよい場所（write、1行に1つ。作業ディレクトリは常に）")}<textarea name="sandbox_write" class="mono" style="min-height:40px">${esc((j.sandbox?.write || []).join("\n"))}</textarea></label>
        <label>${t("つないでよい先（network、1行に1つ。空でどこにも）")}<textarea name="sandbox_network" class="mono" style="min-height:40px" placeholder="api.github.com">${esc((j.sandbox?.network || []).join("\n"))}</textarea></label>
        <label class="toggle" style="color:var(--text);font-size:13px;padding-bottom:0"><input type="checkbox" name="sandbox_allow_bash" ${j.sandbox?.allow_bash ? "checked" : ""}>${t("サンドボックスの中なら、どの Bash のコマンドも確認なしで動かす（allow_bash）")}</label>
      </fieldset>
      <div class="row">
        <label>${t("モデル（省略で既定）")}<input type="text" name="model" value="${esc(j.model)}"></label>
        <label>${t("permission mode（省略で既定）")}<input type="text" name="permission_mode" value="${esc(j.permission_mode)}"></label>
      </div>` : ""}
      <div class="row">
        <label>${t("タイムアウト（分）")}<input type="number" name="timeout_minutes" min="1" max="1440" value="${j.timeout_minutes}"></label>
        <label>${t("振替")}<select name="catch_up">${opt("once", "復帰時に1回実行", j.catch_up)}${opt("skip", "スキップ", j.catch_up)}</select></label>
      </div>
      <div class="row">
        <label>${t("タグ（カンマ区切り）")}<input type="text" name="tags" value="${esc((j.tags || []).join(", "))}" placeholder="backup, report"></label>
      </div>
      <div class="row">
        <label>${t("グループ（カンマ区切り）")}<input type="text" name="groups" value="${esc((j.groups || []).join(", "))}" placeholder="example-api"></label>
        <label>${t("使う slot の数")}<input type="number" name="weight" min="1" value="${j.weight || 1}"></label>
        <label>${t("待ちの上限（20m など。空で上限なし）")}<input type="text" name="max_wait" value="${esc(j.max_wait)}" placeholder="20m"></label>
      </div>
      <label>${t("起動しない時間帯（blackout、1行に1つ。02:00-04:00、mon-fri 12:00-13:00、23:00-01:00 など）")}<textarea name="blackout" style="min-height:50px">${esc((j.blackout || []).join("\n"))}</textarea></label>
      <div class="row">
        <label>${t("残す履歴の件数（空で acron の既定）")}<input type="number" name="history" min="1" max="10000" value="${j.history ?? ""}" placeholder="${defaultHistory}"></label>
        <label>${t("それより古い実行の記録を残す日数（history_days、出力は消す。空で acron の既定）")}<input type="number" name="history_days" min="1" max="366" value="${j.history_days ?? ""}" placeholder="${defaultHistoryDays}"></label>
      </div>
      <div class="row">
        <label class="toggle" style="color:var(--text);font-size:13px"><input type="checkbox" name="interruptible" ${j.interruptible ? "checked" : ""}>${t("一時停止で、実行中のものも止めてよい（interruptible）")}</label>
        <label>${t("止めるときの猶予（SIGTERM から SIGKILL まで。1s〜1m）")}<input type="text" name="stop_grace" value="${esc(j.stop_grace === "10s" ? "" : j.stop_grace)}" placeholder="10s"></label>
        <label>${t("ずらす幅（spread。予定の時刻から最大この分だけあとに起動。ずらす量はジョブ名で決まる。1m〜24h、毎回同じ。期限内に実行・1 回だけのジョブには使えない）")}<input type="text" name="spread" value="${esc(j.spread || "")}" placeholder="${t("なし（例: 15m）")}"></label>
      </div>
      ${j.schedule.type === "within" ? "" : `<div class="row">
        <label>${t("失敗したときの再試行（全部で何回まで。空でしない）")}<input type="number" name="retry_attempts" min="2" max="10" value="${j.retry ? j.retry.max_attempts : ""}" placeholder="${t("しない")}"></label>
        <label>${t("最初の待ち（10s〜30m。倍々に延びる）")}<input type="text" name="retry_backoff" value="${esc(j.retry && j.retry.backoff !== "1m" ? j.retry.backoff : "")}" placeholder="1m"></label>
      </div>
      <div class="days">${[["failed", "失敗"], ["timeout", "タイムアウト"], ["aborted", "中断（途中まで動いたかもしれない）"]].map(([v, l]) =>
        `<label><input type="checkbox" name="retry_on" value="${v}" ${(j.retry ? j.retry.on : ["failed"]).includes(v) ? "checked" : ""}>${t(l)}</label>`).join("")}</div>`}
      <div class="days" title="${j.notify === false ? t("このジョブは notify: false で、知らせません") : t("知らせ方は acron の設定（OS の通知、通知のコマンド）のとおりです")}">${t("失敗のほかに知らせる")}${Object.entries(notifyOnLabel).map(([v, l]) =>
        `<label><input type="checkbox" name="notify_on" value="${v}" ${(j.notify_on || []).includes(v) ? "checked" : ""} ${j.notify === false ? "disabled" : ""}>${t(l)}</label>`).join("")}</div>
      ${e.error ? `<div class="error" role="alert">${esc(e.error)}</div>` : ""}
      <div class="actions">
        <button type="submit" class="primary" ${e.saving ? "disabled" : ""}>${t("保存")}</button>
        <button type="button" id="edit-cancel">${t("キャンセル")}</button>
      </div>
      <div class="desc">${t("編集中は一覧の自動更新を止めています。")}</div>
    </form>
  </section>`;
}

// scheduleFromForm reads the schedule fields of the selected type.
function scheduleFromForm(f) {
  const type = f.elements.type.value, s = { type };
  const tz = f.elements.timezone.value.trim();
  if (tz && type !== "within") s.timezone = tz;
  const list = v => v.split(/[,\s]+/).map(x => x.trim()).filter(Boolean);
  switch (type) {
    case "every": s.interval = f.elements.interval.value.trim(); break;
    case "once": s.at = f.elements.once.value ? [f.elements.once.value] : []; break;
    case "cron": s.expr = f.elements.expr.value.trim(); break;
    case "within":
      for (const k of ["within", "min_interval", "anchor", "retry_after"]) {
        const v = f.elements[k].value.trim();
        if (v) s[k] = v;
      }
      break;
    default:
      s.at = list(f.elements.at.value);
      if (type === "weekly") s.days = [...f.querySelectorAll("input[name=days]:checked")].map(c => c.value);
      if (type === "monthly") s.day = Number(f.elements.day.value) || 0;
  }
  return s;
}

function showFields(f) {
  const want = fieldsOf[f.elements.type.value];
  f.querySelectorAll("[data-for]").forEach(el => el.style.display = want.includes(el.dataset.for) ? "" : "none");
}

let previewTimer = null, previewSeq = 0;
function schedulePreview(f) {
  clearTimeout(previewTimer);
  previewTimer = setTimeout(async () => {
    const seq = ++previewSeq, out = document.getElementById("preview");
    if (!out) return;
    try {
      const p = await api("/api/schedule/preview", { method: "POST", body: JSON.stringify(scheduleFromForm(f)) });
      if (seq !== previewSeq) return;
      out.innerHTML = `<b>${esc(p.schedule_text)}</b><div class="desc">${t("次の予定: ")}${p.next_runs.length ? p.next_runs.map(fmtTime).join(t("、")) : p.schedule.type === "within" ? t("成功のたびに、次の実行を期限までのどこかに決めます") : t("なし（時刻を過ぎています）")}</div>`;
    } catch (e) {
      if (seq !== previewSeq) return;
      out.innerHTML = `<span class="error">${esc(e.message)}</span>`;
    }
  }, 250);
}

function bindEdit() {
  const f = document.getElementById("edit-form");
  if (!f) return;
  showFields(f);
  schedulePreview(f);
  f.elements.type.onchange = () => { showFields(f); schedulePreview(f); };
  f.querySelector("fieldset").oninput = () => schedulePreview(f);
  document.getElementById("edit-cancel").onclick = () => { editing = null; refresh(); };
  f.onsubmit = async ev => {
    ev.preventDefault();
    const j = detail.job;
    const body = {
      version: editing.version,
      description: f.elements.description.value,
      schedule: scheduleFromForm(f),
      workdir: f.elements.workdir.value.trim(),
      timeout_minutes: Number(f.elements.timeout_minutes.value),
      catch_up: f.elements.catch_up.value,
      groups: f.elements.groups.value.split(/[,\s]+/).map(x => x.trim()).filter(Boolean),
      tags: f.elements.tags.value.split(/[,\s]+/).map(x => x.trim()).filter(Boolean),
      weight: Number(f.elements.weight.value) || 1,
      max_wait: f.elements.max_wait.value.trim(),
      interruptible: f.elements.interruptible.checked,
      stop_grace: f.elements.stop_grace.value.trim(),
      spread: f.elements.spread.value.trim(),
      history: Number(f.elements.history.value) || 0,
      history_days: Number(f.elements.history_days.value) || 0,
      blackout: f.elements.blackout.value.split("\n").map(x => x.trim()).filter(Boolean),
    };
    if (j.notify !== false) body.notify_on = [...f.querySelectorAll("input[name=notify_on]:checked")].map(c => c.value);
    if (f.elements.retry_attempts) {
      const n = Number(f.elements.retry_attempts.value);
      if (!n) body.no_retry = true;
      else body.retry = { max_attempts: n, backoff: f.elements.retry_backoff.value.trim() || undefined,
        on: [...f.querySelectorAll("input[name=retry_on]:checked")].map(c => c.value) };
    }
    body[j.kind === "prompt" ? "prompt" : "command"] = f.elements.body.value;
    if (j.kind === "prompt") {
      body.allowed_tools = f.elements.allowed_tools.value.split("\n").map(x => x.trim()).filter(Boolean);
      body.disallowed_tools = f.elements.disallowed_tools.value.split("\n").map(x => x.trim()).filter(Boolean);
      const tools = f.elements.tools.value.trim();
      if (!tools) body.default_tools = true;
      else body.tools = tools === "-" ? [] : tools.split(/[,\s]+/).filter(Boolean);
      body.model = f.elements.model.value.trim();
      body.permission_mode = f.elements.permission_mode.value.trim();
      const failOnDenied = f.elements.on_denied_fail.checked;
      if (failOnDenied !== (j.on_denied === "fail")) body.on_denied = failOnDenied ? "fail" : "warn";
      const lines = name => f.elements[name].value.split("\n").map(x => x.trim()).filter(Boolean);
      if (f.elements.sandbox.checked) {
        body.sandbox = { read: lines("sandbox_read"), write: lines("sandbox_write"), network: lines("sandbox_network"),
          allow_bash: f.elements.sandbox_allow_bash.checked };
      } else if (j.sandbox) {
        body.no_sandbox = true;
      }
    }
    editing.saving = true; editing.error = null;
    f.querySelector("button[type=submit]").disabled = true;
    try {
      await api(`/api/jobs/${encodeURIComponent(editing.name)}`, { method: "PATCH", body: JSON.stringify(body) });
      editing = null;
      await refresh();
    } catch (e) {
      editing.saving = false;
      editing.error = e.status === 409
        ? t("ジョブがほかで変更されました（ジョブファイルの編集など）。キャンセルして最新の内容を確かめてから、もう一度編集してください。")
        : t("保存できませんでした: ") + e.message;
      // Keep what was typed: show the error without rendering the form again.
      const box = f.querySelector(".error") || f.insertBefore(document.createElement("div"), f.querySelector(".actions"));
      box.className = "error"; box.setAttribute("role", "alert"); box.textContent = editing.error;
      f.querySelector("button[type=submit]").disabled = false;
    }
  };
}

document.addEventListener("keydown", e => {
  if (e.key === "Escape" && !editing && (view === "cjob" || view === "cstate")) goBack();
  else if (e.key === "Escape" && !editing && view === "jobs" && selected && !e.target.closest?.("input, textarea, select, dialog")) closeDetail();
});
window.addEventListener("hashchange", () => {
  if (editing && !confirm(t("編集中の内容を破棄します。"))) { history.replaceState(null, "", "#jobs"); return; }
  editing = null; ackForm = null; readHash(); refresh();
});
// The timeline: one handler for the clicks and one tip for all its bars, not
// one each for thousands of bars at each refresh.
// A copy button copies, and the click goes no further: the row of a run
// under it would open its output. In the capture, before those handlers.
$app.addEventListener("click", async e => {
  const b = e.target.closest?.("button[data-copy]");
  if (!b || !$app.contains(b)) return;
  e.stopPropagation(); e.preventDefault();
  try {
    await copyText(b.dataset.copy);
    b.textContent = "✓"; b.classList.add("copied");
    setTimeout(() => { b.textContent = "⧉"; b.classList.remove("copied"); }, 1500);
  } catch { b.textContent = "!"; }
}, true);
$app.addEventListener("click", e => {
  const el = e.target.closest?.("[data-tl-job]");
  if (!el || !$app.contains(el)) return;
  location.hash = "#jobs/" + encodeURIComponent(el.dataset.tlJob) + (el.dataset.tlRun ? "/" + el.dataset.tlRun : "");
});
const $tip = document.createElement("div");
$tip.id = "tl-tip"; $tip.setAttribute("role", "tooltip"); $tip.hidden = true;
document.body.append($tip);
function hideTip() { $tip.hidden = true; }
$app.addEventListener("pointerover", e => {
  // A touch leaves no pointer over the timeline after it.
  overTimeline = e.pointerType !== "touch" && !!e.target.closest?.(".timeline");
  const el = e.target.closest?.("[data-tip]");
  const f = el && tlTips[Number(el.dataset.tip)];
  if (!f) return hideTip();
  $tip.textContent = f(); $tip.hidden = false; moveTip(e);
});
$app.addEventListener("pointermove", e => { if (!$tip.hidden) moveTip(e); });
$app.addEventListener("pointerleave", () => { overTimeline = false; hideTip(); });
function moveTip(e) {
  const w = $tip.offsetWidth, h = $tip.offsetHeight;
  $tip.style.left = `${Math.max(4, Math.min(e.clientX + 12, innerWidth - w - 4))}px`;
  $tip.style.top = `${e.clientY + 16 + h > innerHeight ? e.clientY - h - 8 : e.clientY + 16}px`;
}

refresh();
setInterval(() => refresh({ auto: true }), 5000);

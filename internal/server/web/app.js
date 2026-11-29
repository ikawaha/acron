const $app = document.getElementById("app");
let jobs = [], selected = null, detail = null, logRun = null, logText = null, logInput = null, lastError = null, detailItems = null;
let dryResult = null; // { job, res }: the latest dry run
let showNoItems = false; // the runs whose check found nothing, folded by default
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
// The page shown: the jobs, the queue (#queue) or the timeline (#timeline);
// the hash of the URL keeps it across reloads. #jobs/<name> opens the jobs
// with that job selected, and #jobs/<name>/<run> with the output of that run.
let view = "jobs", queue = null, timeline = null;
// The span of the timeline before now, in hours, kept in the browser.
let timelineHours = 24;
try { timelineHours = Number(localStorage.getItem("acron.timelineHours")) || 24; } catch {}
function readHash() {
  let h = location.hash.slice(1);
  try { h = decodeURIComponent(h); } catch {}
  view = h === "queue" || h === "timeline" ? h : "jobs";
  if (h.startsWith("jobs/") && h.length > 5) {
    const [name, run] = h.slice(5).split("/");
    selected = name; logRun = Number(run) || null;
    history.replaceState(null, "", "#jobs");
  }
}
readHash();
// The jobs checked in the list, by name, for an operation on them all; kept
// across pages and refreshes. bulkStop: a pause also stops the running runs
// of interruptible jobs.
let checked = new Set(), bulkStop = false;
// The events not marked seen yet in this browser (failures beginning, going
// on, over; files that cannot be used), and whether their list is open. The
// daemon keeps nothing of what was seen: the browser keeps the last ID seen,
// and without one shows the events of the last 24 hours.
let unread = [], unreadLast = 0, showEvents = false, eventsSeen = null;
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
// wall is the date and time of d in the time zone z as YYYY-MM-DDTHH:MM.
const wall = (d, z) => d.toLocaleString("sv-SE", { timeZone: z, year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).replace(" ", "T");
const fmtTime = s => {
  if (!s) return "—";
  const d = new Date(s);
  const sameDay = wall(d, tz).slice(0, 10) === wall(new Date(), tz).slice(0, 10);
  const t = d.toLocaleTimeString("ja-JP", { timeZone: tz, hour: "2-digit", minute: "2-digit" });
  return sameDay ? t : d.toLocaleDateString("ja-JP", { timeZone: tz, month: "numeric", day: "numeric" }) + " " + t;
};
const rel = s => {
  if (!s) return "";
  const diff = (new Date(s) - new Date()) / 1000, a = Math.abs(diff);
  const v = a < 60 ? `${Math.round(a)}秒` : a < 3600 ? `${Math.round(a / 60)}分` : a < 86400 ? `${Math.round(a / 3600)}時間` : `${Math.round(a / 86400)}日`;
  return diff >= 0 ? `${v}後` : `${v}前`;
};
const dur = s => s < 60 ? `${s}s` : s < 3600 ? `${Math.floor(s / 60)}m${s % 60}s` : `${Math.floor(s / 3600)}h${Math.floor(s % 3600 / 60)}m`;
// runningNote compares a running run with how long the runs of its job
// usually take (du of the detail): about how long it has left, or that it
// takes longer than usual.
const runningNote = (r, du) => {
  if (!du || r.status !== "running") return "";
  const t = r.duration_sec;
  // A tentative p90 is about the longest run: past it is not "longer than usual" yet.
  // Past twice the p90, and 5 minutes past it, the daemon tells of it as slow.
  if (!du.tentative && t > Math.max(2 * du.p90_seconds, du.p90_seconds + 300)) return `<div class="desc error" title="10 回に 9 回は ${dur(du.p90_seconds)} 以内に終わっています。知らせ（slow）も出しました">ずっと長い（止まっているかもしれません）</div>`;
  if (t > du.p90_seconds && !du.tentative) return `<div class="desc error" title="10 回に 9 回は ${dur(du.p90_seconds)} 以内に終わっています">ふだんより長い</div>`;
  if (t < du.median_seconds) return `<div class="desc">あと ${dur(du.median_seconds - t)} ほど</div>`;
  return `<div class="desc">ふだん ${dur(du.median_seconds)}</div>`;
};
const firstLine = s => String(s ?? "").trim().split("\n")[0];
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const stateLabel = { running: "実行中", queued: "待機中", paused: "一時停止中", failing: "失敗", blocked: "起動不可", overdue: "遅延", stopped: "中止", ok: "正常", idle: "未実行", done: "完了" };
// What each state means, shown when the pointer is on it.
const stateDesc = {
  running: "いま実行している回がある",
  queued: "回がグループの slot や停止時間帯の終わりなどを待っている",
  paused: "一時停止中で、スケジュールでは動かない（今すぐ実行はできる）",
  failing: "最後の回が失敗した（失敗・タイムアウト・中断・拒否）",
  blocked: "回が待っているが、ジョブかグループを直すまで起動しない（グループが定義されていない、slot が足りない）",
  overdue: "期限内に実行する（within）ジョブが、期限までに成功していない",
  stopped: "最後の回を意図して止めた（取り消し、一時停止で止めた）。失敗には数えない",
  ok: "最後の回が成功した",
  idle: "まだ一度も実行していない",
  done: "1 回だけのジョブが成功して終わった",
};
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
const statusLabel = { queued: "待機中", pending: "開始待ち", running: "実行中", success: "成功", failed: "失敗", timeout: "タイムアウト", skipped: "スキップ", aborted: "中断", stopped: "中止", denied: "拒否", no_items: "対象なし" };
const errorKindLabel = { transient: "一時的", permanent: "恒久的", config: "設定の問題" };
const triggerLabel = { schedule: "定期", catchup: "取りこぼし", manual: "手動", retry: "再試行", rerun: "やり直し" };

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

const bulkLabel = { paused: "一時停止", resumed: "再開", unchanged: "変化なし", failed: "失敗" };

// bulkAct pauses or resumes the checked jobs, after a confirmation, and tells
// what became of each.
async function bulkAct(action) {
  const names = [...checked].sort();
  if (!names.length) return;
  const verb = action === "pause" ? "一時停止" : "再開";
  const stop = action === "pause" && bulkStop;
  const head = `${names.length} 件のジョブを${verb}します${stop ? "（interruptible のジョブは、実行中の回も止めます）" : ""}。`;
  const list = names.slice(0, 20).join("\n") + (names.length > 20 ? `\nほか ${names.length - 20} 件` : "");
  if (!confirm(`${head}\n\n${list}`)) return;
  try {
    const res = await api(`/api/jobs/${action}`, { method: "POST", body: JSON.stringify({ names, stop_running: stop }) });
    const n = {};
    res.jobs.forEach(it => n[it.result] = (n[it.result] || 0) + 1);
    const lines = [Object.entries(n).map(([k, v]) => `${bulkLabel[k]} ${v} 件`).join("、")];
    const failed = res.jobs.filter(it => it.result === "failed");
    if (failed.length) lines.push("", "失敗:", ...failed.map(it => `${it.name}: ${it.error}`));
    const stopped = res.jobs.filter(it => it.run === "stopped"), going = res.jobs.filter(it => it.run === "running");
    if (stopped.length) lines.push("", `実行中の回を止めました: ${stopped.map(it => it.name).join(", ")}`);
    if (going.length) lines.push("", `実行中の回は最後まで動きます: ${going.map(it => it.name).join(", ")}`);
    checked = new Set(failed.map(it => it.name));
    alert(lines.join("\n"));
  } catch (e) { alert(e.message); }
  await refresh();
}

async function refresh() {
  // Rendering would replace the form being filled in.
  if (editing) return;
  try {
    // The header and the events are on every page; each page reads what it shows.
    const common = Promise.all([api("/api/status"), api(`/api/events?${eventsSeen !== null ? `after=${eventsSeen}` : "since=24h"}&limit=100`)]);
    if (view === "timeline") {
      const [tl, res, [st, ev]] = await Promise.all([api(`/api/timeline?hours=${timelineHours}`), api(`/api/jobs?${listQuery(1, 0)}`), common]);
      timeline = tl;
      counts = res.counts; fileErrors = res.file_errors || []; tagCounts = res.tags || [];
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
      lastError = null;
      return render();
    }
    if (view === "queue") {
      const [qu, res, [st, ev]] = await Promise.all([api(`/api/queue?${queueQuery()}`), api(`/api/jobs?${listQuery(1, 0)}`), common]);
      queue = qu; groups = { groups: qu.groups, undefined: qu.undefined };
      counts = res.counts; fileErrors = res.file_errors || []; tagCounts = res.tags || [];
      unread = ev.events; unreadLast = ev.last_id;
      tz = st.timezone || undefined; daemonWarnings = st.warnings || []; defaultHistory = st.history;
      queuedRuns = st.queued_runs; blockedRuns = st.blocked || [];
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
    defaultHistory = st.history;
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
  if (resetLog || logRun === null) logRun = detail.runs[0]?.id ?? null;
  if (logRun !== null) {
    try {
      const l = await api(`/api/jobs/${encodeURIComponent(selected)}/log?run=${logRun}&tail=65536`);
      logText = (l.truncated ? "…(先頭を省略)\n" : "") + (l.output || "(出力なし)");
      logInput = l.input || null;
    } catch (e) { logText = "ログを読めませんでした: " + e.message; logInput = null; }
  } else { logText = null; logInput = null; }
}

async function select(name) {
  if (editing && !confirm("編集中の内容を破棄します。")) return;
  editing = null;
  selected = name; logRun = null; runFilter = ""; runsShown = 30;
  await loadDetail(true); render();
  // On a narrow screen the detail comes below the list.
  if (matchMedia("(max-width: 1099px)").matches) document.querySelector(".detail")?.scrollIntoView({ behavior: "smooth" });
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
  const n = encodeURIComponent(selected);
  try {
    if (action === "delete") {
      if (!confirm(`ジョブ「${selected}」を削除します。実行履歴とログも消えます。`)) return;
      await api(`/api/jobs/${n}`, { method: "DELETE" });
      selected = null; detail = null;
    } else if (action === "pause-stop") {
      if (!confirm("一時停止して、実行中の回も止めます（SIGTERM のあと、猶予を過ぎたら SIGKILL）。")) return;
      await api(`/api/jobs/${n}/pause?stop_running=true`, { method: "POST" });
    } else if (action === "force") {
      if (!confirm("グループの空きを待たずに、今すぐ起動します。グループの上限を超えることがあります。")) return;
      await api(`/api/jobs/${n}/run?force=true`, { method: "POST" });
      logRun = null;
    } else {
      const r = await api(`/api/jobs/${n}/${action}`, { method: "POST" });
      if (action === "run") logRun = null;
      if (action === "run" && r?.status === "queued") alert("待ち行列で待っています。待っている理由は詳細の「待機中」に出ます。");
    }
  } catch (e) { alert(e.message); }
  await refresh();
}

function tagsOf(j) {
  return j.tags?.length ? `<div class="tags">${j.tags.map(t => `<span class="tag">${esc(t)}</span>`).join("")}</div>` : "";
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
  return `<div class="filters" role="group" aria-label="状態で絞り込む"><span class="filter-label">状態</span>
    ${btn("", "すべて", showDone ? total : total - (counts.done || 0))}
    ${filterStates.filter(st => alwaysStates.has(st) || counts[st] || stateFilter === st)
      .map(st => btn(st, stateLabel[st], counts[st] || 0, st === "failing" || st === "blocked" ? "bad" : "")).join("")}
    ${counts.done || stateFilter === "done" ? btn("done", stateLabel.done, counts.done || 0) : ""}
    ${counts.done ? `<label class="toggle" ${stateFilter ? 'title="状態で絞り込んでいる間は、その状態のジョブだけを表示します。完了したジョブは「完了」で絞り込むか、「すべて」でこれをオンにすると表示します"' : ""}><input type="checkbox" id="show-done" ${showDone ? "checked" : ""} ${stateFilter ? "disabled" : ""}>完了 <b>${counts.done}</b> も表示</label>` : ""}
  </div>`;
}

// renderFilters shows the tags to filter by, the group filtered by, and the
// switch of the grouped view. The queue page shares the tags and the group,
// but has no grouped view.
function renderFilters(onQueue = false) {
  const hasGroups = !onQueue && ((groups.groups || []).length || (groups.undefined || []).length);
  if (!tagCounts.length && !groupFilter && !hasGroups) return "";
  return `<div class="filters">${tagCounts.length || groupFilter ? '<span class="filter-label">タグ</span>' : ""}
    ${tagCounts.map(t => `<button class="chip ${tagFilter.includes(t.name) ? "on" : ""}" data-tag="${esc(t.name)}" aria-pressed="${tagFilter.includes(t.name)}">${esc(t.name)}<b>${t.jobs}</b></button>`).join("")}
    ${groupFilter ? `<button class="chip on" id="clear-group" title="グループの絞り込みを外す">グループ: ${esc(groupFilter)} ×</button>` : ""}
    ${hasGroups ? `<label class="toggle"><input type="checkbox" id="by-group" ${byGroup ? "checked" : ""}>グループごと</label>` : ""}
  </div>`;
}

// groupedRows puts the jobs under each of their groups, in the order of the
// list. A job in two groups is under both; jobs without groups come last.
function groupedRows(list, row) {
  const sections = [];
  const defined = groups.groups || [];
  for (const g of defined) sections.push({ key: g.name, title: `<b>${esc(g.name)}</b> · 使用中の slot ${g.in_use} / ${g.max_concurrent}${g.waiting.length ? ` · <span class="queue-reason">待機中 ${g.waiting.length}</span>` : ""}`, has: j => (j.groups || []).includes(g.name) });
  for (const name of groups.undefined || []) sections.push({ key: name, title: `<b>${esc(name)}</b> · <span class="error">定義されていません</span>`, has: j => (j.groups || []).includes(name) });
  sections.push({ key: "", title: "<b>グループなし</b>", has: j => !(j.groups || []).length });
  // A folded section shows only its head, with how many jobs it has and
  // how many of them to see to.
  return sections.map(s => {
    const js = list.filter(s.has);
    if (!js.length) return "";
    const open = !folded.has(s.key);
    const bad = js.filter(j => j.state === "failing" || j.state === "blocked").length;
    return `<tr class="section"><td colspan="7"><button class="fold" data-fold="${esc(s.key)}" aria-expanded="${open}" title="${open ? "折りたたむ" : "開く"}"><span class="caret">${open ? "▾" : "▸"}</span>${s.title} · ${js.length} 件${!open && bad ? ` · <span class="error">要対応 ${bad}</span>` : ""}</button></td></tr>${open ? js.map(row).join("") : ""}`;
  }).join("");
}

// groupRules tells the rules of a group in a few words.
function groupRules(g) {
  return [g.queue === "backfill" ? `追い越しあり（${g.starve_after} 待てば止める）` : "追い越しなし",
    g.min_gap && `起動の間隔 ${g.min_gap}`, g.cooldown && `終了後 ${g.cooldown}`,
    g.blackout?.length && `起動しない ${g.blackout.join("、")}${g.timezone ? `（${g.timezone}）` : ""}`].filter(Boolean).join(" · ");
}

// What each kind of wait of a queued run is called, and whether it is
// something to fix rather than to wait for.
const waitLabel = { slots: "slot 待ち", min_gap: "間隔待ち", cooldown: "クールダウン", behind: "順番待ち", too_heavy: "slot が足りない",
  undefined: "グループ未定義", blackout: "停止時間帯", retry: "再試行待ち", running: "実行中" };
const waitBad = new Set(["too_heavy", "undefined"]);

// elapsed tells how long ago the time s was, such as 12分 or 1時間5分.
function elapsed(s) {
  const sec = Math.max(0, Math.floor((Date.now() - new Date(s)) / 1000));
  if (sec < 60) return `${sec}秒`;
  if (sec < 3600) return `${Math.floor(sec / 60)}分${sec % 60 ? `${sec % 60}秒` : ""}`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}時間${Math.floor(sec % 3600 / 60)}分`;
  return `${Math.floor(sec / 86400)}日${Math.floor(sec % 86400 / 3600)}時間`;
}
// remaining tells how long until the time s, or that it passed.
function remaining(s) {
  const sec = Math.floor((new Date(s) - Date.now()) / 1000);
  if (sec <= 0) return "過ぎました";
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
  if (!k) return '<span class="wait-badge">確認待ち</span>';
  return `<span class="wait-badge ${waitBad.has(k) ? "bad" : ""}" title="${esc(r.reason || "")}">${waitLabel[k] || esc(k)}</span>`;
}

// deadlineText tells what happens to a queued run at its deadline, and when.
function deadlineText(r) {
  if (!r.deadline) return "";
  const at = fmtTime(r.deadline);
  if (r.on_deadline === "overdue") {
    return new Date(r.deadline) <= Date.now() ? `${at} の期限を過ぎて遅延しています。優先して起動します` : `${at} までに起動しないと遅延`;
  }
  return `${at} までに起動しなければスキップ`;
}

// queueChip is a queued run in the row of a group: its place, the job, why
// and how long it waits. The kind of its deadline shows in its look: a
// dashed border for a run that becomes overdue, red once it is, and a badge
// for a run that is dropped at it; the times are in its title.
function queueChip(r) {
  const late = r.deadline && new Date(r.deadline) <= Date.now();
  const due = r.on_deadline === "overdue" ? (late ? "overdue" : "due") : "";
  const title = [r.reason || "", r.wait?.until ? `${fmtTime(r.wait.until)} まで` : "", deadlineText(r),
    r.holds_back ? "後ろの回を止めています" : ""].filter(Boolean).join("\n");
  const deadlineBadge = r.on_deadline === "skip" ? `<span class="dl-badge" data-soon="${esc(r.deadline)}">スキップ</span>`
    : due === "overdue" ? '<span class="dl-badge soon">遅延</span>' : "";
  return `<button class="qchip ${r.holds_back ? "holds" : ""} ${due}" data-qjob="${esc(r.job)}" title="${esc(title)}">
    <span class="qpos">${r.position}</span><span class="qname">${esc(r.job)}</span>
    ${waitBadge(r)}<span class="muted" data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span>${deadlineBadge}
  </button>`;
}

// slotCell is a running run in the slots of a group, as wide as its weight.
function slotCell(r) {
  const prog = r.timeout_at ? `<span class="bar"><i data-progress="${esc(r.started_at)}|${esc(r.timeout_at)}"></i></span>` : "";
  return `<button class="slot used" style="grid-column: span ${r.weight}" data-qjob="${esc(r.job)}"
    title="${esc(r.job)}${r.run_id ? ` #${r.run_id}` : ""} · ${fmtTime(r.started_at)} から${r.timeout_at ? ` · タイムアウト ${fmtTime(r.timeout_at)}` : ""}">
    <span class="qname">${esc(r.job)}</span><span class="muted" data-since="${esc(r.started_at)}">${elapsed(r.started_at)}</span>${prog}</button>`;
}

// blockedFix tells what to change so that a run that cannot start does.
function blockedFix(w) {
  const g = w?.group || "";
  if (w?.kind === "undefined") return `~/.acron/groups/${g}.yaml でグループ ${g} を定義するか、ジョブの groups を直してください`;
  if (w?.kind === "too_heavy") return `ジョブの weight を ${w.max ?? ""} 以下にするか、グループ ${g} の max_concurrent を増やしてください`;
  return "";
}

// renderBlockedAlert tells, on the jobs page, of the runs that cannot start
// until their job or group is changed: they never start as they are.
function renderBlockedAlert() {
  if (!blockedRuns.length) return "";
  return `<section class="file-errors" role="alert">
    <b>起動できないジョブが ${blockedRuns.length} 件あります。</b>ジョブかグループを直すまで、待ち続けます。
    <ul>${blockedRuns.map(b => `<li><button class="link" data-qjob="${esc(b.job)}">${esc(b.job)}</button>: ${esc(b.reason)}。${esc(blockedFix(b.wait))}</li>`).join("")}</ul>
  </section>`;
}

// renderBlockedPanel shows the runs that cannot start apart from the queue,
// with no place in it, and what to change.
function renderBlockedPanel() {
  const bs = queue?.blocked || [];
  if (!bs.length) return "";
  return `<section class="panel">
    <h3 class="panel-title error">起動できない回 <span class="muted">${bs.length} 件 · ジョブかグループを直すまで起動しません</span></h3>
    <div class="lanes">${bs.map(r => `<div class="lane">
      <div class="lane-head"><button class="qchip blocked" data-qjob="${esc(r.job)}" title="${esc([r.reason, blockedFix(r.wait)].filter(Boolean).join("\n"))}">
        <span class="qname">${esc(r.job)}</span>${waitBadge(r)}</button></div>
      <div class="lane-body">${esc(r.reason || "")} <span class="muted">（<span data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span> 待っています）</span><div class="desc">${esc(blockedFix(r.wait))}</div></div>
    </div>`).join("")}</div>
  </section>`;
}

// renderQueuePage shows the slots of each group with the runs in them and
// the runs that wait for them, then the whole queue in its order.
// renderTimelinePage draws the runs of the jobs over time, one row a job,
// under their groups, with the runs planned after now.
function renderTimelinePage() {
  const tl = timeline;
  if (!tl) return `<main><div class="col"><section class="panel"><div class="empty">読み込み中…</div></section></div></main>`;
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
  const runBars = j => j.runs.map(r => {
    const start = Date.parse(r.started_at), end = r.finished_at ? Date.parse(r.finished_at) : now;
    const label = `#${r.id} ${statusLabel[r.status] || r.status} ${fmtTime(r.started_at)}${r.finished_at ? ` – ${fmtTime(r.finished_at)}` : ""}${r.duration_note === "long" ? "（ふだんより長い）" : r.duration_note === "short" ? "（ふだんより短い）" : ""}`;
    const attrs = `data-tl-job="${esc(j.name)}" data-tl-run="${r.id}"`;
    if (r.status === "skipped" || r.status === "no_items") {
      return `<circle cx="${pct(start)}%" cy="11" r="3" class="tl-dot tl-${r.status}" ${attrs}><title>${esc(label)}</title></circle>`;
    }
    let out = "";
    if (r.queued_at) {
      const [x, w] = span(Date.parse(r.queued_at), r.status === "queued" ? now : start);
      out += `<rect x="${x}%" y="6" width="${w}%" height="10" class="tl-wait" ${attrs}><title>${esc(`#${r.id} 待ち行列 ${fmtTime(r.queued_at)} から`)}</title></rect>`;
    }
    if (r.status !== "queued") {
      const [x, w] = span(start, end);
      out += `<rect x="${x}%" y="4" width="${w}%" height="14" rx="2" class="tl-run tl-${r.status}${r.duration_note ? " tl-note" : ""}" ${attrs}><title>${esc(label)}</title></rect>`;
    }
    return out;
  }).join("");
  const planBars = j => j.planned.map(p => {
    const at = Date.parse(p.at);
    if (p.deadline) {
      const [x, w] = span(at, Math.min(Date.parse(p.deadline), to));
      return `<rect x="${x}%" y="5" width="${w}%" height="12" rx="2" class="tl-window"><title>${esc(`${fmtTime(p.at)} – ${fmtTime(p.deadline)} のどこかで実行（期限内に実行）`)}</title></rect>`;
    }
    const [x, w] = span(at, at + (j.median_seconds || 0) * 1000);
    return `<rect x="${x}%" y="5" width="${w}%" height="12" rx="2" class="tl-plan"><title>${esc(`予定 ${fmtTime(p.at)}${j.median_seconds ? `（ふだん ${dur(j.median_seconds)}）` : ""}`)}</title></rect>`;
  }).join("");
  const row = j => `<div class="tl-row">
      <button class="tl-name" data-tl-job="${esc(j.name)}" title="${esc(stateLabel[j.state] || j.state)}"><span class="state s-${j.state}"><span class="dot"></span></span>${esc(j.name)}</button>
      <svg class="tl-track" height="22" role="img" aria-label="${esc(j.name)} の実行">${gridLines}${planBars(j)}${runBars(j)}${nowLine}</svg>
    </div>`;
  // Under the groups, as the grouped list: a job in two groups is under both.
  const sections = [];
  const names = [...new Set(tl.jobs.flatMap(j => j.groups))].sort();
  for (const g of names) sections.push([g, tl.jobs.filter(j => j.groups.includes(g))]);
  const none = tl.jobs.filter(j => !j.groups.length);
  if (none.length) sections.push(["", none]);
  const body = !tl.jobs.length ? `<div class="empty">ジョブはまだありません。</div>`
    : !names.length ? tl.jobs.map(row).join("")
    : sections.map(([g, js]) => {
      const key = "tl:" + g, open = !folded.has(key);
      return `<div class="tl-group"><button class="fold" data-fold="${esc(key)}" aria-expanded="${open}">${open ? "▾" : "▸"} ${g ? `グループ ${esc(g)}` : "グループなし"} <span class="muted">${js.length}</span></button></div>${open ? js.map(row).join("") : ""}`;
    }).join("");
  const hoursBtn = (h, label) => `<button class="chip ${timelineHours === h ? "on" : ""}" data-tl-hours="${h}" aria-pressed="${timelineHours === h}">${label}</button>`;
  return `<main><div class="col"><section class="panel timeline">
    <div class="filters" role="group" aria-label="期間"><span class="filter-label">期間</span>${hoursBtn(1, "1 時間")}${hoursBtn(3, "3 時間")}${hoursBtn(6, "6 時間")}${hoursBtn(24, "24 時間")}${hoursBtn(168, "7 日")}
      <span class="tl-legend"><i class="tl-key tl-success"></i>成功 <i class="tl-key tl-failed"></i>失敗 <i class="tl-key tl-running"></i>実行中 <i class="tl-key tl-wait"></i>待ち行列 <i class="tl-key tl-plan"></i>予定 <i class="tl-key tl-window"></i>期限内に実行</span></div>
    <div class="tl-row tl-axis"><span class="tl-name"></span><div class="tl-ticks">${ticks.filter((t, i) => pct(t) > 2 && pct(t) < 96 && (innerWidth >= 700 || ticks.length <= 6 || i % 2 === 0)).map(t => `<span style="left:${pct(t)}%">${tickLabel(t)}</span>`).join("")}<span class="tl-now-label" style="left:${pct(now)}%">今</span></div></div>
    ${body}
    <div class="desc" style="padding:10px 12px">棒にポインターを合わせると詳細、クリックするとその回の出力を開きます。予定の長さは、ふだんの実行時間（直近の成功の中央値）です。実行の記録は、ジョブごとに直近 ${defaultHistory || 100} 回（ジョブの history）と最後の成功などだけを残すので、それより前は描けません。</div>
  </section></div></main>`;
}

function renderQueuePage() {
  if (!queue) return '<main><section class="panel"><div class="empty">読み込み中…</div></section></main>';
  const gs = queue.groups || [];
  const lane = (title, sub, cells, waiting, attrs = "") => `<div class="lane" ${attrs}>
      <div class="lane-head">${title}${sub ? `<div class="desc">${sub}</div>` : ""}</div>
      <div class="lane-body">${cells}<div class="qchips">${waiting.length ? waiting.map(queueChip).join("") : '<span class="muted">waiting なし</span>'}</div></div>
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
      ${running.map(slotCell).join("")}${others ? `<span class="slot other" style="grid-column: span ${others}" title="絞り込みに合わないジョブの実行が使っている slot">ほかのジョブ</span>` : ""}${Array.from({ length: free }, () => '<span class="slot free">空き slot</span>').join("")}</div>`;
    const sub = [`slot <b class="${over ? "error" : ""}">${g.in_use} / ${g.max_concurrent}</b>`, esc(groupRules(g)),
      g.next_start_at ? `次の起動 ${fmtTime(g.next_start_at)} 以降` : ""].filter(Boolean).join(" · ");
    return lane(`<button class="link" data-qgroup="${esc(g.name)}" title="このグループのジョブを一覧で見る">${esc(g.name)}</button>`, sub, cells, inGroup(queue.queued, g.name));
  });
  const plainRunning = queue.running.filter(r => !(r.groups || []).length);
  const plainQueued = queue.queued.filter(r => !(r.groups || []).length);
  if (plainRunning.length || plainQueued.length || !lanes.length) {
    const cells = plainRunning.length ? `<div class="slots plain">${plainRunning.map(r => slotCell({ ...r, weight: 1 })).join("")}</div>` : "";
    lanes.push(lane("<b>グループなし</b>", "slot を使いません。waiting になるのは停止時間帯や再試行のときです", cells, plainQueued));
  }
  const rows = queue.queued.map(r => `<tr data-qjob="${esc(r.job)}">
      <td class="nowrap">${r.position}</td>
      <td><div class="name">${esc(r.job)}</div><div class="desc">#${r.run_id} · ${triggerLabel[r.trigger] || esc(r.trigger)}${r.weight > 1 ? ` · slot ${r.weight}` : ""}</div></td>
      <td class="nowrap hide-sm"><span data-since="${esc(r.queued_at)}">${elapsed(r.queued_at)}</span><div class="desc">${fmtTime(r.queued_at)} から</div></td>
      <td>${waitBadge(r)} <span class="queue-reason">${esc(r.reason || "スケジューラがまだ見ていません")}</span>${r.holds_back ? '<div class="desc">後ろの回を止めています</div>' : ""}</td>
      <td class="nowrap">${r.deadline ? `${fmtTime(r.deadline)} ${r.on_deadline === "overdue" ? "遅延" : "スキップ"}<div class="desc qdeadline" data-until="${esc(r.deadline)}">${remaining(r.deadline)}</div>` : '<span class="muted">—</span>'}</td>
      <td class="hide-sm">${(r.groups || []).length ? r.groups.map(esc).join(", ") : '<span class="muted">—</span>'}</td>
    </tr>`).join("");
  const filtered = tagFilter.length || groupFilter;
  const filters = renderFilters(true);
  return `<main class="queue-page">
    ${filters ? `<section class="panel">${filters}${filtered ? '<div class="desc" style="padding:0 12px 10px">絞り込みに合うジョブの回だけを出しています。番号は待ち行列の全体での順番です。</div>' : ""}</section>` : ""}
    ${renderBlockedPanel()}
    <section class="panel">
      <h3 class="panel-title">slot と waiting</h3>
      <div class="lanes">${lanes.join("")}</div>
    </section>
    <section class="panel">
      <h3 class="panel-title">待ち行列 <span class="muted">${queue.queued.length} 件 · スケジューラが判定する順（スキップされる時刻や期限が近いものが先、次に積まれた順）</span></h3>
      ${rows ? `<table><thead><tr><th>#</th><th>ジョブ</th><th class="hide-sm">待った時間</th><th>理由</th><th class="nowrap">スキップ / 遅延</th><th class="hide-sm">グループ</th></tr></thead><tbody>${rows}</tbody></table>`
        : `<div class="empty">${filtered ? "絞り込みに合う、待っている回はありません。" : "待っている回はありません。"}</div>`}
    </section>
  </main>`;
}

function renderLogin() {
  $app.innerHTML = `<div class="login"><h1>acron</h1>
    <p>ダッシュボードを開くには、ターミナルで次のコマンドを実行してください。</p><pre>acron ui</pre></div>`;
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

function render() {
  const count = st => counts[st] || 0;
  const all = Object.values(counts).reduce((a, b) => a + b, 0);
  const attention = count("failing") + count("blocked");
  const shown = jobs;
  const th = (key, label, cls = "") => {
    const on = sort.key === key, desc = sort.desc ?? naturalDesc[key];
    return `<th data-sort="${key}" class="${cls} ${on ? "sorted" : ""}" aria-sort="${on ? (desc ? "descending" : "ascending") : "none"}">${label}${on ? (desc ? " ↓" : " ↑") : ""}</th>`;
  };
  const pages = byGroup ? 1 : Math.ceil(total / pageSize);
  const pager = pages > 1 ? `<div class="pager">
      <span>${page * pageSize + 1}–${Math.min((page + 1) * pageSize, total)} / ${total}</span>
      <button data-page="-1" ${page === 0 ? "disabled" : ""}>前へ</button>
      <button data-page="1" ${page >= pages - 1 ? "disabled" : ""}>次へ</button></div>` : "";
  const row = j => `
    <tr data-name="${esc(j.name)}" class="${j.name === selected ? "selected" : ""} ${j.state === "done" ? "done-row" : ""}">
      <td class="pick"><input type="checkbox" data-pick="${esc(j.name)}" ${checked.has(j.name) ? "checked" : ""} aria-label="${esc(j.name)} を選ぶ"></td>
      <td><span class="state s-${j.state}" title="${esc(stateDesc[j.state] || "")}"><span class="dot"></span>${stateLabel[j.state]}</span></td>
      <td><div class="name">${esc(j.name)}${j.warnings?.length ? ' <span class="error" title="定義に注意点があります">⚠</span>' : ""}</div>${j.description ? `<div class="desc">${esc(j.description)}</div>` : ""}${tagsOf(j)}${j.usage ? `<div class="desc">7 日で ${j.usage.runs_7d} 回${j.usage.cost_usd_7d ? `（$${j.usage.cost_usd_7d.toFixed(2)}）` : ""}</div>` : ""}</td>
      <td class="hide-sm"><span class="nowrap">${esc(j.schedule_text)}</span><div class="desc">${isOnce(j) ? "1回だけ · " : ""}${j.kind === "prompt" ? "claude" : "command"}</div></td>
      <td class="nowrap">${j.next_run_at ? `${fmtTime(j.next_run_at)}<div class="desc">${rel(j.next_run_at)}</div>` : '<span class="muted">—</span>'}</td>
      <td class="nowrap">${recentRuns(j)}</td>
      <td class="nowrap hide-sm">${j.last_success ? `<button class="last-ok" data-job="${esc(j.name)}" data-run="${j.last_success.id}">${fmtTime(j.last_success.started_at)}<div class="desc">${rel(j.last_success.started_at)}</div></button>` : '<span class="muted">—</span>'}</td>
    </tr>`;
  const rows = byGroup ? groupedRows(shown, row) : shown.map(row).join("");
  const filtering = tagFilter.length || groupFilter;

  const allShown = shown.length > 0 && shown.every(j => checked.has(j.name));
  const bulk = checked.size ? `<div class="bulk" role="toolbar" aria-label="選んだジョブの操作">
      <b>${checked.size} 件を選択中</b>
      <button data-bulk="pause">一時停止</button>
      <label class="toggle" title="interruptible のジョブだけが止まります。ほかのジョブの実行中の回は最後まで動きます"><input type="checkbox" id="bulk-stop" ${bulkStop ? "checked" : ""}>実行中の回も止める</label>
      <button data-bulk="resume">再開</button>
      ${total > shown.length && allShown ? `<button id="pick-matching">絞り込みに合う ${total} 件をすべて選ぶ</button>` : ""}
      <button id="pick-clear">選択を解除</button>
    </div>` : "";
  const list = renderStates() + renderFilters() + bulk + (shown.length ? `<table><thead><tr><th class="pick"><input type="checkbox" id="pick-all" ${allShown ? "checked" : ""} aria-label="表示中のジョブをすべて選ぶ"></th>${th("state", "状態")}${th("name", "ジョブ")}<th class="hide-sm">スケジュール</th>${th("next_run", "次回")}${th("last_run", "直近")}<th class="hide-sm nowrap">最後の成功</th></tr></thead><tbody>${rows}</tbody></table>${pager}${byGroup && total > groupedLimit ? `<div class="desc" style="padding:10px 12px">${groupedLimit} 件まで表示しています（全 ${total} 件）。タグやグループで絞り込んでください。</div>` : ""}`
    : filtering ? `<div class="empty">条件に合うジョブはありません。<br><button class="chip" id="clear-filters">絞り込みを外す</button></div>`
    : stateFilter ? `<div class="empty">${esc(stateLabel[stateFilter] || stateFilter)}のジョブはありません。<br><button class="chip" data-state="">すべてを表示</button></div>`
    : all ? `<div class="empty">完了したジョブだけです。上の「完了も表示」で表示できます。</div>`
    : `<div class="empty">ジョブはまだありません。<br>Claude に定期タスクを頼むと、ここに表示されます。</div>`);

  $app.innerHTML = `
    <header>
      <h1>acron</h1>
      <nav class="tabs" aria-label="ページ">
        <a href="#jobs" class="${view === "jobs" ? "on" : ""}" ${view === "jobs" ? 'aria-current="page"' : ""}>ジョブ${attention ? ` <b class="tab-alert" title="${esc([count("failing") && `失敗 ${count("failing")}`, count("blocked") && `起動不可 ${count("blocked")}`].filter(Boolean).join("・"))}">${attention}</b>` : ""}</a>
        <a href="#queue" class="${view === "queue" ? "on" : ""}" ${view === "queue" ? 'aria-current="page"' : ""}>待ち行列${queuedRuns ? ` <b>${queuedRuns}</b>` : ""}</a>
        <a href="#timeline" class="${view === "timeline" ? "on" : ""}" ${view === "timeline" ? 'aria-current="page"' : ""}>タイムライン</a>
      </nav>
      ${unread.length ? `<button id="events-btn" class="events-btn" aria-expanded="${showEvents}">未確認の知らせ <b>${unread.length}</b></button>` : ""}
      <div class="updated">${lastError ? `<span class="error">更新失敗: ${esc(lastError)}</span>` : "更新 " + new Date().toLocaleTimeString("ja-JP", { timeZone: tz })}<span class="tz" title="acron のタイムゾーン。時刻はすべてこのタイムゾーンで表示します">${esc(tz || "システムのローカル時刻")}</span></div>
      <button id="logout" class="logout" title="このブラウザーのログインを終えます。すべてのブラウザーのログインを終えるには acron ui -logout">ログアウト</button>
    </header>
    ${showEvents && unread.length ? `<section class="events" aria-label="未確認の知らせ">
      <table><tbody>${unread.slice().reverse().map(e => `<tr>
        <td class="nowrap muted">${fmtTime(e.at)}</td>
        <td><button class="link" data-open="${esc(e.job)}">${esc(e.job)}</button></td>
        <td class="${["failed", "still_failing", "blocked", "slow", "file_error"].includes(e.kind) ? "error" : "ok-text"}">${esc(e.text)}${e.error && e.kind !== "blocked" && e.kind !== "slow" ? `<div class="desc">${esc(firstLine(e.error))}</div>` : ""}</td>
      </tr>`).join("")}</tbody></table>
      <div class="actions" style="padding:0 12px 10px"><button id="events-ack" class="primary">確認済みにする</button><button id="events-close">閉じる</button></div>
    </section>` : ""}
    ${daemonWarnings.filter(w => w.kind === "scheduler_stalled").map(w => `<section class="file-errors" role="alert">
      <b>スケジューラが止まっています。</b>ジョブは起動しません。<code>acron restart</code> で再起動してください。<div class="desc">${esc(w.message)}</div>
    </section>`).join("")}
    ${daemonWarnings.some(w => w.kind === "mcp_over_tcp") ? `<section class="file-errors" role="alert">
      <b>古い版の MCP の登録が使われています。</b>Claude Code がトークンを TCP のアドレスに送っています。<code>acron mcp -add</code> をもう一度実行し、ソケットを使う登録に置き換えてください。既定の設定（<code>CLAUDE_CONFIG_DIR</code> なし、<code>~/.claude.json</code>）と、使っている <code>CLAUDE_CONFIG_DIR</code> ごとに 1 回ずつです（<code>CLAUDE_CONFIG_DIR=~/.claude</code> は既定とは別の設定になります）。
    </section>` : ""}
    ${view === "jobs" ? renderBlockedAlert() : ""}
    ${fileErrors.length ? `<section class="file-errors" role="alert">
      <b>使えないジョブファイルが ${fileErrors.length} 件あります。</b>以前に読めたジョブは、最後に読めた定義のまま動きます。
      <ul>${fileErrors.map(e => `<li><code>${esc(e.file)}</code>: ${esc(e.error)}</li>`).join("")}</ul>
    </section>` : ""}
    ${view === "queue" ? renderQueuePage() : view === "timeline" ? renderTimelinePage() : `<main class="${detail ? "has-detail" : ""}">
      <div class="col"><section class="panel">${list}</section></div>
      ${detail ? renderDetail() : ""}
    </main>`}`;
  $app.querySelectorAll("tbody tr[data-name]").forEach(tr => tr.onclick = () => select(tr.dataset.name));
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
  $app.querySelectorAll("[data-tl-job]").forEach(el => el.onclick = () => {
    location.hash = "#jobs/" + encodeURIComponent(el.dataset.tlJob) + (el.dataset.tlRun ? "/" + el.dataset.tlRun : "");
  });
  $app.querySelectorAll("button[data-tl-hours]").forEach(b => b.onclick = () => {
    timelineHours = Number(b.dataset.tlHours);
    try { localStorage.setItem("acron.timelineHours", String(timelineHours)); } catch {}
    refresh();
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

function renderDetail() {
  if (editing) return renderEdit();
  const j = detail.job;
  const noItems = detail.runs.filter(r => r.status === "no_items").length;
  const runs = detail.runs.filter(r => showNoItems || runFilter || r.status !== "no_items").map(r => `
    <tr data-run="${r.id}" class="${r.id === logRun ? "selected" : ""}" style="cursor:pointer">
      <td class="mono">#${r.id}</td><td>${fmtTime(r.started_at)}</td>
      <td class="st-${r.status}">${statusLabel[r.status]}${r.exit_code != null && !["success", "stopped", "denied"].includes(r.status) ? ` (${r.exit_code})` : ""}</td>
      <td>${r.status === "queued" ? "待機 " : ""}${dur(r.duration_sec)}${runningNote(r, detail.duration)}${r.duration_note ? `<div class="desc error" title="${r.duration_note === "long" ? "10 回に 9 回が収まる長さの 2 倍（と 5 分）を超えました" : "ふだんの 10 分の 1 未満で終わりました。何もせずに終わったのかもしれません"}">${r.duration_note === "long" ? "ふだんより長い" : "ふだんより短い"}</div>` : ""}${r.items ? `<div class="desc">項目 ${r.items}</div>` : ""}${r.cost_usd != null ? `<div class="desc">$${r.cost_usd.toFixed(3)}${r.num_turns ? ` · ${r.num_turns} ターン` : ""}</div>` : ""}</td><td class="muted">${triggerLabel[r.trigger]}${r.attempt > 1 ? ` ${r.attempt}回目` : ""}${r.not_before ? `<div class="desc">${fmtTime(r.not_before)} から</div>` : ""}${r.rerun_of ? `<div class="desc">#${r.rerun_of} の入力で</div>` : ""}</td>
    </tr>${r.error ? `<tr><td></td><td colspan="4" class="desc ${r.status === "stopped" || r.status === "skipped" ? "" : "error"}">${r.status === "denied" ? `拒否されたツール: ${esc((r.denied_tools || []).join(", "))}（allowed_tools に足すか、プロンプトを見直す）` : esc(r.error)}${r.error_kind ? `<span class="muted">（${errorKindLabel[r.error_kind]}）</span>` : ""}</td></tr>` : ""}`).join("");
  return `<section class="panel detail">
    <h2>${esc(j.name)}</h2>${j.description ? `<div class="muted">${esc(j.description)}</div>` : ""}
    ${(j.warnings || []).map(w => `<div class="desc error">⚠ ${esc(w)}</div>`).join("")}
    ${j.file_error ? `<div class="desc error">ジョブファイルを使えません（最後に読めた定義で動いています）: ${esc(j.file_error)}</div>` : ""}
    <div class="actions">
      <button data-act="run">今すぐ実行</button>
      <button data-act="dry-run" title="本処理は動かさず、待つかどうか、事前チェックが見つけるもの、渡す入力を確かめます">試しに実行</button>
      ${j.groups?.length && j.state !== "running" ? '<button data-act="force">制限を無視して実行</button>' : ""}
      ${j.state === "running" ? '<button data-act="cancel">実行を止める</button>' : ""}
      ${j.state === "queued" ? '<button data-act="cancel">待機を取り消す</button>' : ""}
      ${j.enabled ? '<button data-act="pause">一時停止</button>' : oncePassed(j) ? "" : '<button data-act="resume">再開</button>'}
      ${j.state === "running" && j.interruptible ? '<button data-act="pause-stop">一時停止して実行も止める</button>' : ""}
      <button data-act="edit">編集</button>
      <button data-act="delete" class="danger">削除</button>
    </div>
    ${dryResult && dryResult.job === j.name ? renderDryRun(dryResult.res) : ""}
    <dl>
      <dt>スケジュール</dt><dd>${esc(j.schedule_text)}<div class="desc mono">${j.schedule_source ? `ファイルの記述: ${esc(j.schedule_source)}` : esc(scheduleFields(j.schedule))}</div>${oncePassed(j) ? '<div class="desc">1回だけのジョブです。予定の時刻を過ぎました。「今すぐ実行」でやり直せます</div>' : ""}</dd>
      <dt>次回</dt><dd>${j.next_run_at ? `${fmtTime(j.next_run_at)}（${rel(j.next_run_at)}）` : "—"}${(j.next_runs || []).length > 1 ? `<div class="desc">その後: ${j.next_runs.slice(1).map(fmtTime).join("、")}</div>` : ""}</dd>
      <dt>作業ディレクトリ</dt><dd class="mono">${esc(j.workdir)}</dd>
      ${j.kind === "prompt" ? `<dt>ツール</dt><dd>
        <div><span class="muted">確認なしで使える（allowed_tools）:</span> <span class="mono">${esc((j.allowed_tools || []).join(", ") || "—")}</span></div>
        <div><span class="muted">使えない（disallowed_tools）:</span> <span class="mono">${esc((j.disallowed_tools || []).join(", ") || "—")}</span></div>
        <div><span class="muted">組み込みツール（tools）:</span> <span class="mono">${j.default_tools ? "既定" : esc((j.tools || []).join(", ") || "なし（MCP だけ）")}</span></div></dd>
      <dt>モデル</dt><dd>${j.model ? `<span class="mono">${esc(j.model)}</span>` : "既定"}${j.permission_mode ? `<div class="desc">permission mode: <span class="mono">${esc(j.permission_mode)}</span></div>` : ""}</dd>` : ""}
      ${j.deadline ? `<dt>期限</dt><dd>${fmtTime(j.deadline)}（${rel(j.deadline)}）${j.state === "overdue" ? '<div class="desc error">期限を過ぎています。起動できしだい、ほかのジョブより先に起動します</div>' : '<div class="desc">この時刻までに次の実行を起動します</div>'}</dd>` : ""}
      ${j.queue_reason ? `<dt>待機中</dt><dd class="${j.state === "blocked" ? "error" : "queue-reason"}">${esc(j.queue_reason)}${j.state === "blocked" ? `<div class="desc">${esc(blockedFix(j.queue_wait))}</div>` : ""}${j.queue_deadline && j.schedule.type !== "within" ? `<div class="desc">${fmtTime(j.queue_deadline)} までに起動しなければスキップ（max_wait）</div>` : ""}</dd>` : ""}
      ${j.max_wait ? `<dt>待ちの上限</dt><dd>${esc(j.max_wait)}</dd>` : ""}
      ${j.tags?.length ? `<dt>タグ</dt><dd>${tagsOf(j)}</dd>` : ""}
      ${j.check ? `<dt>事前チェック</dt><dd class="mono">${esc(j.check.command)}<div class="desc">新しい項目があるときだけ、1 回に ${j.check.max_items} 件まで${j.check.mode === "per_item" ? "、項目ごとに 1 回ずつ" : "まとめて"}実行${j.check.dedupe ? `。済みの項目は ${j.check.dedupe_ttl_days} 日覚え、${j.check.max_item_attempts} 回失敗した項目は止める` : ""}</div></dd>` : ""}
      ${j.blackout?.length ? `<dt>起動しない時間帯</dt><dd>${j.blackout.map(esc).join("、")}${j.schedule.timezone ? `（${esc(j.schedule.timezone)}）` : ""}<div class="desc">この間に来た実行は、終わるまで待ちます。グループの時間帯も効きます</div></dd>` : ""}
      <dt>グループ</dt><dd>${j.groups?.length ? `${j.groups.map(esc).join(", ")}${j.weight > 1 ? `（slot ${j.weight}）` : ""}` : "—"}</dd>
      <dt>最後の成功</dt><dd>${j.last_success ? `<button class="last-ok" data-job="${esc(j.name)}" data-run="${j.last_success.id}">${fmtTime(j.last_success.started_at)}（${rel(j.last_success.started_at)}、#${j.last_success.id}）</button>` : "まだありません"}${j.consecutive_failures ? `<div class="desc error">${j.last_success ? "そのあと" : "これまで"} ${j.consecutive_failures} 回連続で失敗</div>` : ""}</dd>
      ${detail.duration ? `<dt>ふだんの実行時間</dt><dd>${detail.duration.tentative
        ? `<span class="muted">${dur(detail.duration.median_seconds)}ほど（参考値）</span><div class="desc">成功した ${detail.duration.runs} 回から。成功が 10 回たまるまでは参考値で、ふだんより長くても知らせません</div>`
        : `${dur(detail.duration.median_seconds)}ほど<div class="desc">10 回に 9 回は ${dur(detail.duration.p90_seconds)} 以内（直近の成功した ${detail.duration.runs} 回から。待ち行列で待った時間は含めない）</div>`}</dd>` : ""}
      ${j.usage ? `<dt>起動回数</dt><dd>24 時間で ${j.usage.runs_24h} 回、7 日で ${j.usage.runs_7d} 回${j.usage.cost_usd_7d ? `<div class="desc">費用 24 時間 $${j.usage.cost_usd_24h.toFixed(2)}、7 日 $${j.usage.cost_usd_7d.toFixed(2)}</div>` : ""}</dd>` : ""}
      <dt>タイムアウト</dt><dd>${j.timeout_minutes}分</dd>
      <dt>実行中の停止</dt><dd>${j.interruptible ? "一時停止で止められる" : "一時停止では止めない"}<div class="desc">止めるときは SIGTERM のあと ${esc(j.stop_grace || "10s")} 待って SIGKILL</div></dd>
      <dt>履歴</dt><dd>${j.history ?? defaultHistory} 件まで残す${j.history ? "" : "（acron の既定）"}<div class="desc">最後の成功と、連続した失敗の最初の回は、それより古くても残します</div></dd>
      <dt>再試行</dt><dd>${j.retry ? `失敗したら最大 ${j.retry.max_attempts} 回まで（${esc(j.retry.backoff)} から倍々に待つ）<div class="desc">対象: ${(j.retry.on || []).map(o => statusLabel[o] || o).join("、")}。知らせるのは最後の回だけ</div>` : "しない"}</dd>
      <dt>取りこぼし</dt><dd>${j.catch_up === "once" ? "復帰時に1回実行" : "スキップ"}</dd>
    </dl>
    <h3>${j.kind === "prompt" ? "プロンプト" : "コマンド"}</h3>
    <pre>${esc(j.kind === "prompt" ? j.prompt : j.command)}</pre>
    ${detailItems ? renderItems() : ""}
    <h3>実行履歴 <span class="muted">${runsTotal} 回${runFilter ? `（${runFilters[runFilter].label}）` : ""}</span></h3>
    <div class="filters run-filters" role="group" aria-label="実行を状態で絞り込む">${Object.entries(runFilters).map(([k, f]) =>
      `<button class="chip ${runFilter === k ? "on" : ""}" data-run-filter="${k}" aria-pressed="${runFilter === k}">${f.label}</button>`).join("")}</div>
    ${noItems && !runFilter ? `<label class="toggle desc"><input type="checkbox" id="show-no-items" ${showNoItems ? "checked" : ""}>対象のなかった回 ${noItems} 件も表示</label>` : ""}
    ${detail.runs.length ? `<table class="runs"><tbody>${runs}</tbody></table>` : `<div class="muted">${runFilter ? "この状態の回は残っていません" : "まだ実行されていません"}</div>`}
    ${runsMore ? `<div class="actions"><button id="runs-more">もっと見る（${detail.runs.length} / ${runsTotal} 回）</button></div>` : ""}
    ${detail.runs.length && !runsMore ? `<div class="desc">残っている回はここまでです。ジョブは直近 ${j.history ?? defaultHistory} 回と、最後の成功、連続した失敗の最初の回を残し、それより古い回は消します。</div>` : ""}
    ${logRun !== null ? renderLog() : ""}
  </section>`;
}

const itemLabel = { done: "済み", failed: "失敗", dead: "止めた" };
const dryLabel = { new: "対象", later: "次の回", done: "済み", dead: "止めた" };

// renderDryRun shows what a run would do now.
function renderDryRun(d) {
  const c = d.check;
  return `<div class="panel dry" style="margin:12px 0;padding:12px">
    <h3 style="margin-top:0">試しに実行した結果 <button data-act="dry-close">閉じる</button></h3>
    <div>${d.wait_reason ? `今起動すると待ちます: ${esc(d.wait_reason)}` : "今起動すると、すぐ動きます"}</div>
    ${c ? `<div class="desc mono">事前チェック: ${esc(c.command)}</div>
      ${c.error ? `<div class="error">チェックが失敗しました: ${esc(c.error)}</div>` : ""}
      ${c.log?.trim() ? `<pre>${esc(c.log)}</pre>` : ""}
      ${c.items.length ? `<table class="runs"><tbody>${c.items.map(it => `<tr><td class="${it.status === "new" ? "st-success" : "muted"}">${dryLabel[it.status]}</td><td class="mono">${esc(it.line)}</td></tr>`).join("")}</tbody></table>` : (c.error ? "" : '<div class="muted">項目はありません</div>')}` : ""}
    <div style="margin-top:8px">${d.would_run ? (d.processes > 1 ? `本処理が項目ごとに ${d.processes} 回動きます（下は 1 回目に渡すもの）` : "本処理が動きます") : "本処理は動きません（対象がないか、チェックが失敗）"}</div>
    ${d.would_run ? `${d.error ? `<div class="error">${esc(d.error)}</div>` : ""}
      ${d.args?.length ? `<div class="desc mono">${esc(d.args.join(" "))}</div>` : ""}
      <div class="desc mono">workdir: ${esc(d.workdir)} · timeout: ${d.timeout_minutes}m${(d.env || []).map(e => ` · ${esc(e)}`).join("")}</div>
      ${d.stdin ? `<details open><summary class="desc">渡す入力</summary><pre>${esc(d.stdin)}</pre></details>` : ""}` : ""}
  </div>`;
}

// renderItems shows the items the runs of the job took.
function renderItems() {
  const dead = detailItems.filter(it => it.status === "dead").length;
  return `<h3>項目 ${detailItems.length}${dead ? ` <button data-reset-items="dead">止めた ${dead} 件を戻す</button>` : ""}</h3>
    ${detailItems.length ? `<table class="runs"><tbody>${detailItems.slice(0, 30).map(it => `<tr><td class="mono">${esc(it.key)}</td>
      <td class="${it.status === "done" ? "st-success" : "st-failed"}">${itemLabel[it.status]}${it.attempts ? `（失敗 ${it.attempts}）` : ""}</td>
      <td>${fmtTime(it.updated_at)}</td><td class="muted">${it.run ? `#${it.run}` : ""}</td></tr>`).join("")}</tbody></table>` : '<div class="muted">まだありません</div>'}`;
}

async function resetItems(status) {
  if (!confirm(status === "dead" ? "止めた項目を戻します。次のチェックで、また対象になります。" : "項目を忘れます。")) return;
  try {
    await api(`/api/jobs/${encodeURIComponent(selected)}/items/reset`, { method: "POST", body: JSON.stringify({ status }) });
  } catch (e) { alert(e.message); }
  await refresh();
}

// renderLog shows the output of the selected run, what it ran, and a button
// to run it again with that input.
function renderLog() {
  const r = detail.runs.find(x => x.id === logRun);
  const done = r && !["queued", "pending", "running"].includes(r.status);
  const body = logInput && (logInput.kind === "prompt" ? logInput.prompt : logInput.command);
  const changed = logInput && body !== (detail.job.kind === "prompt" ? detail.job.prompt : detail.job.command);
  return `<h3>出力 #${logRun}${done && r.input_saved ? ` <button data-rerun="${logRun}" title="この回のプロンプト（コマンド）、作業ディレクトリ、ツール、モデルで、もう一度実行します">この回の入力でやり直す</button>` : ""}</h3>
    ${r?.output_truncated ? '<div class="desc queue-reason">出力が上限（config.yaml の log.max_size、既定 10MiB）を超えたので、始めと終わりだけを残し、間を省きました。</div>' : ""}
    ${logInput ? `<details><summary class="desc">この回の入力${changed ? "（今の定義と違います）" : ""}</summary><pre>${esc(body)}</pre><div class="desc mono">workdir: ${esc(logInput.workdir)}${logInput.model ? ` · model: ${esc(logInput.model)}` : ""} · timeout: ${logInput.timeout_minutes}m</div></details>` : ""}
    <pre>${esc(logText)}</pre>`;
}

async function rerun(id) {
  try {
    const r = await api(`/api/jobs/${encodeURIComponent(selected)}/runs/${id}/rerun`, { method: "POST" });
    logRun = null;
    if (r?.status === "queued") alert("待ち行列で待っています。待っている理由は詳細の「待機中」に出ます。");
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
  const opt = (v, label, cur) => `<option value="${v}" ${v === cur ? "selected" : ""}>${label}</option>`;
  return `<section class="panel detail">
    <h2>${esc(j.name)} を編集</h2>
    <div class="desc">保存するとジョブファイル（${esc(j.name)}.yaml）に書きます。コメントと項目の順は残ります。</div>
    ${j.state === "queued" ? `<div class="desc queue-reason">待っている実行が 1 件あります。保存すると、その実行も新しい定義で起動します。</div>` : ""}
    <form class="edit" id="edit-form" autocomplete="off">
      <label>説明<input type="text" name="description" value="${esc(j.description)}"></label>
      <fieldset>
        <legend>スケジュール</legend>
        ${j.schedule_source ? `<div class="desc">ファイルでは <code>${esc(j.schedule_source)}</code> と書かれています。スケジュールを変えると、種類と項目の形で書き直します。</div>` : ""}
        <div class="row">
          <label>種類<select name="type">${scheduleTypes.map(([v, l]) => opt(v, l, s.type)).join("")}</select></label>
          ${field("interval", `<label>間隔（30m、2h、1h30m）<input type="text" name="interval" value="${esc(s.interval)}" placeholder="30m"></label>`)}
          ${field("day", `<label>日（1〜31）<input type="number" name="day" min="1" max="31" value="${esc(s.day)}"></label>`)}
          ${field("at", `<label>時刻（カンマ区切り）<input type="text" name="at" value="${esc(s.type === "once" ? "" : (s.at || []).join(", "))}" placeholder="09:00, 18:00"></label>`)}
          ${field("once", `<label>日時<input type="datetime-local" name="once" value="${esc(s.type === "once" ? s.at[0] : "")}"></label>`)}
          ${field("expr", `<label>cron 式<input type="text" name="expr" class="mono" value="${esc(s.expr)}" placeholder="0 9 * * 1-5"></label>`)}
        </div>
        ${field("within", `<div class="row">
          <label>期限（前回の成功からこの時間内に実行。1h など）<input type="text" name="within" value="${esc(s.within)}" placeholder="1h"></label>
          <label>最短の間隔（空で期限の半分）<input type="text" name="min_interval" value="${esc(s.min_interval)}" placeholder="30m"></label>
          <label>基準<select name="anchor">${opt("", "成功して終わった時刻", s.anchor || "")}${opt("start", "開始した時刻（失敗も含む）", s.anchor || "")}</select></label>
          <label>失敗後のやり直し（空で 5m）<input type="text" name="retry_after" value="${esc(s.retry_after)}" placeholder="5m"></label>
        </div>`)}
        ${field("days", `<div class="days">${dayNames.map(([v, l]) => `<label><input type="checkbox" name="days" value="${v}" ${(s.days || []).includes(v) ? "checked" : ""}>${l}</label>`).join("")}</div>`)}
        ${field("timezone", `<label>タイムゾーン（省略すると acron のタイムゾーン）<input type="text" name="timezone" value="${esc(s.timezone)}" placeholder="Asia/Tokyo"></label>`)}
        <div class="preview" id="preview"></div>
      </fieldset>
      <label>${j.kind === "prompt" ? "プロンプト" : "コマンド"}<textarea name="body">${esc(j.kind === "prompt" ? j.prompt : j.command)}</textarea></label>
      <label>作業ディレクトリ<input type="text" name="workdir" class="mono" value="${esc(j.workdir)}"></label>
      ${j.kind === "prompt" ? `
      <label>確認なしで使ってよいツール（allowed_tools、1行に1つ。制限ではありません）<textarea name="allowed_tools" style="min-height:70px">${esc((j.allowed_tools || []).join("\n"))}</textarea></label>
      <label>使えなくするツール（disallowed_tools、1行に1つ）<textarea name="disallowed_tools" style="min-height:50px">${esc((j.disallowed_tools || []).join("\n"))}</textarea></label>
      <label>使える組み込みツールを絞る（tools、カンマ区切り。空で既定、- でなし）<input type="text" name="tools" class="mono" value="${j.default_tools ? "" : esc((j.tools || []).join(", ") || "-")}" placeholder="既定"></label>
      <div class="row">
        <label>モデル（省略で既定）<input type="text" name="model" value="${esc(j.model)}"></label>
        <label>permission mode（省略で既定）<input type="text" name="permission_mode" value="${esc(j.permission_mode)}"></label>
      </div>` : ""}
      <div class="row">
        <label>タイムアウト（分）<input type="number" name="timeout_minutes" min="1" max="1440" value="${j.timeout_minutes}"></label>
        <label>取りこぼし<select name="catch_up">${opt("once", "復帰時に1回実行", j.catch_up)}${opt("skip", "スキップ", j.catch_up)}</select></label>
      </div>
      <div class="row">
        <label>タグ（カンマ区切り）<input type="text" name="tags" value="${esc((j.tags || []).join(", "))}" placeholder="backup, 取り込み"></label>
      </div>
      <div class="row">
        <label>グループ（カンマ区切り）<input type="text" name="groups" value="${esc((j.groups || []).join(", "))}" placeholder="example-api"></label>
        <label>使う slot の数<input type="number" name="weight" min="1" value="${j.weight || 1}"></label>
        <label>待ちの上限（20m など。空で上限なし）<input type="text" name="max_wait" value="${esc(j.max_wait)}" placeholder="20m"></label>
      </div>
      <label>起動しない時間帯（blackout、1行に1つ。02:00-04:00、mon-fri 12:00-13:00、23:00-01:00 など）<textarea name="blackout" style="min-height:50px">${esc((j.blackout || []).join("\n"))}</textarea></label>
      <div class="row">
        <label>残す履歴の件数（空で acron の既定）<input type="number" name="history" min="1" max="10000" value="${j.history ?? ""}" placeholder="${defaultHistory}"></label>
      </div>
      <div class="row">
        <label class="toggle" style="color:var(--text);font-size:13px"><input type="checkbox" name="interruptible" ${j.interruptible ? "checked" : ""}>一時停止で、実行中の回も止めてよい（interruptible）</label>
        <label>止めるときの猶予（SIGTERM から SIGKILL まで。1s〜1m）<input type="text" name="stop_grace" value="${esc(j.stop_grace === "10s" ? "" : j.stop_grace)}" placeholder="10s"></label>
        <label>ずらす幅（spread。予定の時刻から最大この分だけあとに起動。ずらす量はジョブ名で決まる。1m〜24h、毎回同じ。期限内に実行・1 回だけのジョブには使えない）<input type="text" name="spread" value="${esc(j.spread || "")}" placeholder="なし（例: 15m）"></label>
      </div>
      ${j.schedule.type === "within" ? "" : `<div class="row">
        <label>失敗したときの再試行（全部で何回まで。空でしない）<input type="number" name="retry_attempts" min="2" max="10" value="${j.retry ? j.retry.max_attempts : ""}" placeholder="しない"></label>
        <label>最初の待ち（10s〜30m。倍々に延びる）<input type="text" name="retry_backoff" value="${esc(j.retry && j.retry.backoff !== "1m" ? j.retry.backoff : "")}" placeholder="1m"></label>
      </div>
      <div class="days">${[["failed", "失敗"], ["timeout", "タイムアウト"], ["aborted", "中断（途中まで動いたかもしれない）"]].map(([v, l]) =>
        `<label><input type="checkbox" name="retry_on" value="${v}" ${(j.retry ? j.retry.on : ["failed"]).includes(v) ? "checked" : ""}>${l}</label>`).join("")}</div>`}
      ${e.error ? `<div class="error" role="alert">${esc(e.error)}</div>` : ""}
      <div class="actions">
        <button type="submit" class="primary" ${e.saving ? "disabled" : ""}>保存</button>
        <button type="button" id="edit-cancel">キャンセル</button>
      </div>
      <div class="desc">編集中は一覧の自動更新を止めています。</div>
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
      out.innerHTML = `<b>${esc(p.schedule_text)}</b><div class="desc">次の予定: ${p.next_runs.length ? p.next_runs.map(fmtTime).join("、") : "なし（時刻を過ぎています）"}</div>`;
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
      blackout: f.elements.blackout.value.split("\n").map(x => x.trim()).filter(Boolean),
    };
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
        ? "ジョブがほかで変更されました（ジョブファイルの編集など）。キャンセルして最新の内容を確かめてから、もう一度編集してください。"
        : "保存できませんでした: " + e.message;
      // Keep what was typed: show the error without rendering the form again.
      const box = f.querySelector(".error") || f.insertBefore(document.createElement("div"), f.querySelector(".actions"));
      box.className = "error"; box.setAttribute("role", "alert"); box.textContent = editing.error;
      f.querySelector("button[type=submit]").disabled = false;
    }
  };
}

window.addEventListener("hashchange", () => {
  if (editing && !confirm("編集中の内容を破棄します。")) { history.replaceState(null, "", "#jobs"); return; }
  editing = null; readHash(); refresh();
});
refresh();
setInterval(refresh, 5000);

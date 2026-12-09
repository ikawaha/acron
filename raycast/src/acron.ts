// The daemon of acron, over the socket in its data directory, as the CLI and
// the app talk to it: no token and no login, for the user who runs the
// daemon only. And the words and the times of the summary page of the
// dashboard, in the language of the daemon.
import { getPreferenceValues } from "@raycast/api";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";

// home is the data directory of acron, from the preferences (~/.acron).
export function home(): string {
  const h = (getPreferenceValues<{ home?: string }>().home ?? "").trim() || "~/.acron";
  if (h === "~") return os.homedir();
  return h.startsWith("~/") ? path.join(os.homedir(), h.slice(2)) : h;
}

// DaemonError is a request the daemon did not answer (down is true: it does
// not run, or the data directory is not there) or refused.
export class DaemonError extends Error {
  constructor(
    message: string,
    readonly down = false,
  ) {
    super(message);
  }
}

// socket is the socket of the daemon, once the data directory is known to be
// the user's and closed to the others. The clients of acron in Go ask the
// system who listens on the socket, which Node cannot; in such a directory,
// no one else can have put a socket.
function socket(): string {
  const dir = home();
  let st: fs.Stats;
  try {
    st = fs.statSync(dir);
  } catch {
    throw new DaemonError(`No data directory of acron at ${dir}`, true);
  }
  if (st.uid !== process.getuid?.()) throw new DaemonError(`${dir} is not yours`);
  if (st.mode & 0o077) throw new DaemonError(`${dir} is open to other users: chmod 700 it`);
  return path.join(dir, "acron.sock");
}

// call sends a request to the REST API of the daemon, and reads its answer
// as JSON.
export function call<T>(method: "GET" | "POST", p: string, body?: unknown): Promise<T> {
  return new Promise((resolve, reject) => {
    let socketPath: string;
    try {
      socketPath = socket();
    } catch (err) {
      return reject(err);
    }
    const data = body === undefined ? undefined : JSON.stringify(body);
    const req = http.request(
      {
        socketPath,
        path: p,
        method,
        headers: data ? { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(data) } : {},
        timeout: 15000,
      },
      (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (c: Buffer) => chunks.push(c));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          if ((res.statusCode ?? 500) >= 400) return reject(new DaemonError(messageOf(text) || `${res.statusCode}`));
          try {
            resolve((text ? JSON.parse(text) : {}) as T);
          } catch (err) {
            reject(err);
          }
        });
      },
    );
    req.on("timeout", () => req.destroy(new DaemonError("The daemon of acron did not answer")));
    req.on("error", (err: NodeJS.ErrnoException) =>
      reject(
        err.code === "ENOENT" || err.code === "ECONNREFUSED"
          ? new DaemonError(`The daemon of acron does not run (${socketPath})`, true)
          : err,
      ),
    );
    if (data) req.write(data);
    req.end();
  });
}

// messageOf is the message of an error of the daemon: the message of a
// Goa error, or the text.
function messageOf(text: string): string {
  try {
    const v = JSON.parse(text);
    if (typeof v?.message === "string") return v.message;
  } catch {
    // not JSON
  }
  return text.trim();
}

export type UsualDuration = { median_seconds: number; p90_seconds: number; runs: number; tentative: boolean };

export type Run = {
  id: number;
  status: string;
  trigger?: string;
  started_at?: string;
  finished_at?: string;
  duration_sec?: number;
  error?: string;
  exit_code?: number;
};

export type Wait = { kind?: string; group?: string; max?: number; until?: string };

export type Job = {
  name: string;
  description?: string;
  state: string;
  acknowledged?: boolean;
  schedule_text?: string;
  next_run_at?: string;
  deadline?: string;
  consecutive_failures?: number;
  last_run?: Run;
  queue_reason?: string;
  queue_wait?: Wait;
  groups?: string[];
  tags?: string[];
  usual_duration?: UsualDuration;
};

export type JobList = { jobs: Job[]; counts: Record<string, number>; file_errors?: { file: string; error: string }[] | null };

export type QueuedRun = {
  position: number;
  run_id: number;
  job: string;
  queued_at: string;
  groups?: string[];
  wait?: Wait;
  reason?: string;
  deadline?: string;
  on_deadline?: string;
};

export type RunningRun = { job: string; run_id: number; started_at: string; timeout_at?: string; groups?: string[] };

export type Group = { name: string; max_concurrent: number; in_use: number };

export type Queue = { running: RunningRun[]; queued?: QueuedRun[]; blocked?: QueuedRun[]; groups?: Group[] };

export type Event = { id: number; at: string; job?: string; kind: string; text: string };

export type Status = { lang?: string; timezone?: string; warnings?: { kind: string }[] };

export type JobDetail = { job: Job; runs?: Run[] };

export type RunLog = { job: string; run: Run; output: string; truncated: boolean };

// The language of the daemon: Japanese, or English.
let lang = "en";
let tz: string | undefined;

// setStatus takes the language and the time zone of the daemon.
export function setStatus(st: Status) {
  lang = st.lang === "ja" ? "ja" : "en";
  tz = st.timezone || undefined;
}

export const ja = () => lang === "ja";

// paren puts x in parentheses of the language: （x） or " (x)".
export const paren = (x: string) => (ja() ? `（${x}）` : ` (${x})`);

// en is the English of the words, as the dashboard has them (i18n.js).
const en: Record<string, string> = {
  実行中: "Running",
  待機中: "Queued",
  一時停止中: "Paused",
  失敗: "Failed",
  起動不可: "Blocked",
  遅延: "Overdue",
  中止: "Stopped",
  正常: "OK",
  未実行: "Idle",
  完了: "Done",
  開始待ち: "Pending",
  成功: "Success",
  タイムアウト: "Timeout",
  スキップ: "Skipped",
  中断: "Aborted",
  拒否: "Denied",
  対象なし: "No items",
  まとめ: "Summary",
  要対応: "To see to",
  待ち行列: "Queue",
  次の予定: "Next",
  最近のお知らせ: "Recent events",
  今すぐ実行: "Run now",
  対応済みにする: "Mark as handled",
  止める: "Stop",
  取り消す: "Cancel",
  確認済みにする: "Mark as seen",
  "slot 待ち": "slots",
  間隔待ち: "min gap",
  クールダウン: "cooldown",
  順番待ち: "behind",
  "slot が足りない": "too heavy",
  グループ未定義: "undefined group",
  停止時間帯: "blackout",
  再試行待ち: "retry",
  先読みで見送り: "lookahead",
  確認待ち: "not looked at yet",
  ふだんより長い: "longer than usual",
  "ずっと長い（止まっているかもしれません）": "much longer than usual (it may be stuck)",
  "あと {d} ほど": "about {d} left",
  "ふだん {d}": "usually {d}",
  "{d}ほど（参考値）": "about {d} (tentative)",
  "{n} 回続けて失敗": "failed {n} times in a row",
  "{at} の期限を過ぎています": "past its deadline, {at}",
  期限を過ぎています: "past its deadline",
  "{at} までに起動しないと遅延": "Overdue unless it starts by {at}",
  "{at} までに起動しなければスキップ": "Skipped unless it starts by {at}",
  "{at} の期限を過ぎて遅延しています。優先して起動します": "Overdue since its deadline {at}: it starts before the others",
  "スケジューラが止まっています": "The scheduler is stuck",
  "acron restart で再起動してください": "Restart it with acron restart",
  "使えないジョブファイルが {n} 件あります": "{n} job files cannot be used",
  "ダッシュボードで直し方を確かめてください": "See the dashboard for how to fix them",
  "{state}のジョブはありません": "No jobs are {state}",
  "絞り込み": "Show",
  "要対応のジョブはありません": "No jobs to see to",
  "~/.acron/groups/{g}.yaml でグループ {g} を定義するか、ジョブの groups を直してください":
    "Define the group {g} in ~/.acron/groups/{g}.yaml, or change the groups of the job",
  "ジョブの weight を {max} 以下にするか、グループ {g} の max_concurrent を増やしてください":
    "Make the weight of the job {max} or less, or raise the max_concurrent of the group {g}",
  "ジョブを表示": "Show the Job",
  "ダッシュボードで開く": "Open in the Dashboard",
  "まとめを開く": "Open the Summary Page",
  "ジョブ名をコピー": "Copy the Name of the Job",
  読み直す: "Reload",
  "待ち行列で待っています": "It waits in the queue",
  "実行を始めました": "Started a run",
  "対応済みにしました": "Marked as handled",
  "止めました": "Stopped",
  "取り消しました": "Canceled",
  "実行できません": "Cannot run it",
  "対応済みにできません": "Cannot mark it as handled",
  "止められません": "Cannot stop it",
  "取り消せません": "Cannot cancel it",
  "開けません": "Cannot open it",
  "「{name}」の実行中のものを止め、待っている実行を取り消しますか？": "Stop the run of {name} going on, and cancel its runs waiting?",
  "「{name}」の待っている実行を取り消しますか？": "Cancel the runs of {name} waiting?",
  "何をしたか（任意）": "What was done (optional)",
  "失敗に対応したことにします。ジョブは失敗のままですが、次にまた失敗するまで要対応に出ません。":
    "Marks the failure as seen to. The job stays failed, but is not among the jobs to see to until it fails again.",
  メモ: "Note",
  出力: "Output",
  "出力はありません": "No output",
  "まだ実行していません": "It has not run yet",
  "末尾だけを表示しています": "Only the tail is shown",
  "実行 #{id}": "Run #{id}",
  状態: "State",
  スケジュール: "Schedule",
  次回: "Next run",
  前回: "Last run",
  ふだんの実行時間: "Usual duration",
  グループ: "Groups",
  タグ: "Tags",
  "acron のデーモンにつながりません": "Cannot reach the daemon of acron",
  "acron start で起動してください": "Start it with acron start",
};

// t is the text in the language of the daemon, with the {names} filled in.
export function t(text: string, vars: Record<string, string | number> = {}): string {
  let s = ja() ? text : (en[text] ?? text);
  for (const [k, v] of Object.entries(vars)) s = s.split(`{${k}}`).join(String(v));
  return s;
}

export const stateLabel = (s: string) =>
  t(
    {
      running: "実行中",
      queued: "待機中",
      paused: "一時停止中",
      failing: "失敗",
      blocked: "起動不可",
      overdue: "遅延",
      stopped: "中止",
      ok: "正常",
      idle: "未実行",
      done: "完了",
    }[s] ?? s,
  );

export const statusLabel = (s: string) =>
  t(
    {
      queued: "待機中",
      pending: "開始待ち",
      running: "実行中",
      success: "成功",
      failed: "失敗",
      timeout: "タイムアウト",
      skipped: "スキップ",
      aborted: "中断",
      stopped: "中止",
      denied: "拒否",
      no_items: "対象なし",
    }[s] ?? s,
  );

const waitLabels: Record<string, string> = {
  slots: "slot 待ち",
  min_gap: "間隔待ち",
  cooldown: "クールダウン",
  behind: "順番待ち",
  too_heavy: "slot が足りない",
  undefined: "グループ未定義",
  blackout: "停止時間帯",
  retry: "再試行待ち",
  running: "実行中",
  lookahead: "先読みで見送り",
};
export const waitLabel = (k?: string) => (k ? t(waitLabels[k] ?? k) : t("確認待ち"));
// waitBad tells a wait to fix rather than to wait for.
export const waitBad = (k?: string) => k === "too_heavy" || k === "undefined";

const locale = () => (ja() ? "ja-JP" : "en-US");
const day = (d: Date) => new Intl.DateTimeFormat("en-CA", { timeZone: tz, dateStyle: "short" }).format(d);

// fmtTime is the time of s, with its date unless it is today.
export function fmtTime(s?: string): string {
  if (!s) return "—";
  const d = new Date(s);
  const hm = new Intl.DateTimeFormat(locale(), { timeZone: tz, hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d);
  if (day(d) === day(new Date())) return hm;
  return new Intl.DateTimeFormat(locale(), { timeZone: tz, month: "numeric", day: "numeric" }).format(d) + " " + hm;
}

// rel is how long until s, or since: 5分後, 2時間前, in 5m, 2h ago.
export function rel(s?: string): string {
  if (!s) return "";
  const diff = (new Date(s).getTime() - Date.now()) / 1000;
  const a = Math.abs(diff);
  if (!ja()) {
    const v = a < 60 ? `${Math.round(a)}s` : a < 3600 ? `${Math.round(a / 60)}m` : a < 86400 ? `${Math.round(a / 3600)}h` : `${Math.round(a / 86400)}d`;
    return diff >= 0 ? `in ${v}` : `${v} ago`;
  }
  const v = a < 60 ? `${Math.round(a)}秒` : a < 3600 ? `${Math.round(a / 60)}分` : a < 86400 ? `${Math.round(a / 3600)}時間` : `${Math.round(a / 86400)}日`;
  return diff >= 0 ? `${v}後` : `${v}前`;
}

// elapsed is how long ago s was: 12分, 1時間5分, 12m, 1h5m.
export function elapsed(s: string): string {
  const sec = Math.max(0, Math.floor((Date.now() - new Date(s).getTime()) / 1000));
  if (!ja()) {
    if (sec < 60) return `${sec}s`;
    if (sec < 3600) return `${Math.floor(sec / 60)}m${sec % 60 ? `${sec % 60}s` : ""}`;
    if (sec < 86400) return `${Math.floor(sec / 3600)}h${Math.floor((sec % 3600) / 60)}m`;
    return `${Math.floor(sec / 86400)}d${Math.floor((sec % 86400) / 3600)}h`;
  }
  if (sec < 60) return `${sec}秒`;
  if (sec < 3600) return `${Math.floor(sec / 60)}分${sec % 60 ? `${sec % 60}秒` : ""}`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}時間${Math.floor((sec % 3600) / 60)}分`;
  return `${Math.floor(sec / 86400)}日${Math.floor((sec % 86400) / 3600)}時間`;
}

// dur is a number of seconds, shortly: 45s, 3m20s, 1h5m.
export const dur = (s: number) =>
  s < 60 ? `${s}s` : s < 3600 ? `${Math.floor(s / 60)}m${s % 60}s` : `${Math.floor(s / 3600)}h${Math.floor((s % 3600) / 60)}m`;

// usual tells how long the runs of a job usually take.
export const usual = (du?: UsualDuration) =>
  !du ? "" : du.tentative ? t("{d}ほど（参考値）", { d: dur(du.median_seconds) }) : dur(du.median_seconds);

// runningNote compares a running run with how long the runs of its job
// usually take, as the summary page does; bad is for a run longer than usual.
export function runningNote(startedAt: string, du?: UsualDuration): { text: string; bad: boolean } | null {
  if (!du) return null;
  const took = Math.floor((Date.now() - new Date(startedAt).getTime()) / 1000);
  if (!du.tentative && took > Math.max(2 * du.p90_seconds, du.p90_seconds + 300))
    return { text: t("ずっと長い（止まっているかもしれません）"), bad: true };
  if (!du.tentative && took > du.p90_seconds) return { text: t("ふだんより長い"), bad: true };
  if (took < du.median_seconds) return { text: t("あと {d} ほど", { d: dur(du.median_seconds - took) }), bad: false };
  return { text: t("ふだん {d}", { d: dur(du.median_seconds) }), bad: false };
}

const firstLine = (s?: string) => String(s ?? "").trim().split("\n")[0];

function blockedFix(w?: Wait): string {
  const g = w?.group ?? "";
  if (w?.kind === "undefined") return t("~/.acron/groups/{g}.yaml でグループ {g} を定義するか、ジョブの groups を直してください", { g });
  if (w?.kind === "too_heavy") return t("ジョブの weight を {max} 以下にするか、グループ {g} の max_concurrent を増やしてください", { g, max: w.max ?? "" });
  return "";
}

// reason tells why a job is to be seen to, in a line, as the summary page does.
export function reason(j: Job): string {
  if (j.state === "blocked") return [j.queue_reason, blockedFix(j.queue_wait)].filter(Boolean).join(ja() ? "。" : ". ");
  if (j.state === "overdue") return j.deadline ? t("{at} の期限を過ぎています", { at: fmtTime(j.deadline) }) : t("期限を過ぎています");
  if (j.state === "queued") return j.queue_reason ?? "";
  return [
    j.last_run ? `${statusLabel(j.last_run.status)} ${fmtTime(j.last_run.started_at)}` : "",
    (j.consecutive_failures ?? 0) > 1 ? t("{n} 回続けて失敗", { n: j.consecutive_failures ?? 0 }) : "",
    ["failing", "stopped"].includes(j.state) && j.last_run?.error ? firstLine(j.last_run.error) : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

// deadlineText tells what happens to a queued run at its deadline, and when.
export function deadlineText(r: QueuedRun): string {
  if (!r.deadline) return "";
  const at = fmtTime(r.deadline);
  if (r.on_deadline === "overdue")
    return new Date(r.deadline).getTime() <= Date.now()
      ? t("{at} の期限を過ぎて遅延しています。優先して起動します", { at })
      : t("{at} までに起動しないと遅延", { at });
  return t("{at} までに起動しなければスキップ", { at });
}

// trouble tells an event of trouble (red), as the summary page does; good
// news is green, and the missed times plain.
export const trouble = (e: Event) => ["failed", "still_failing", "blocked", "slow", "file_error"].includes(e.kind);
export const plain = (e: Event) => e.kind === "missed" || e.kind === "denied";

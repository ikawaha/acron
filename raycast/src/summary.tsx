// What the summary page of acron shows (#compact of the dashboard, the
// window of the app): the jobs to see to, the runs going on, the queue, the
// next runs and the events of 24 hours; and, chosen in the dropdown, the
// jobs in a state. It reads them again every 5 seconds while it is open.
import { Action, ActionPanel, Color, Icon, List, LocalStorage } from "@raycast/api";
import { getProgressIcon, usePromise } from "@raycast/utils";
import { useEffect, useState } from "react";
import {
  call,
  DaemonError,
  deadlineText,
  elapsed,
  Event,
  fmtTime,
  Job,
  JobList,
  plain,
  Queue,
  reason,
  rel,
  RunningRun,
  runningNote,
  stateLabel,
  Status,
  setStatus,
  t,
  trouble,
  usual,
  UsualDuration,
  waitBad,
  waitLabel,
} from "./acron";
import { JobActions, openDashboard } from "./actions";
import { JobView } from "./job";

// The states counted at the top of the summary page, which the dropdown
// shows the jobs of.
const states = ["failing", "blocked", "overdue", "running", "queued"];
const bad = new Set(["failing", "blocked", "overdue"]);

type Summary = {
  status: Status;
  counts: Record<string, number>;
  fileErrors: number;
  attention: Job[];
  running: (RunningRun & { du?: UsualDuration })[];
  queue: Queue;
  next: Job[];
  events: Event[];
};

async function loadSummary(): Promise<Summary> {
  const live = ["ok", "idle", "failing", "overdue", "stopped", "queued", "running"].map((s) => `state=${s}`).join("&");
  const [status, att, next, queue, running, ev] = await Promise.all([
    call<Status>("GET", "/api/status"),
    call<JobList>("GET", "/api/jobs?state=failing&state=blocked&state=overdue&acknowledged=false&limit=50"),
    call<JobList>("GET", `/api/jobs?sort=next_run&limit=8&${live}`),
    call<Queue>("GET", "/api/queue"),
    // How long the runs of the jobs running usually take.
    call<JobList>("GET", "/api/jobs?state=running&limit=50"),
    call<{ events: Event[] }>("GET", "/api/events?since=24h&limit=20"),
  ]);
  setStatus(status);
  const du = new Map(running.jobs.map((j) => [j.name, j.usual_duration]));
  return {
    status,
    counts: att.counts,
    fileErrors: att.file_errors?.length ?? 0,
    attention: att.jobs,
    running: queue.running.map((r) => ({ ...r, du: du.get(r.job) })),
    queue,
    next: next.jobs.filter((j) => j.next_run_at),
    events: ev.events.slice().reverse(),
  };
}

async function loadState(state: string): Promise<{ status: Status; jobs: Job[]; counts: Record<string, number> }> {
  const [status, list] = await Promise.all([
    call<Status>("GET", "/api/status"),
    call<JobList>("GET", `/api/jobs?state=${encodeURIComponent(state)}&limit=200`),
  ]);
  setStatus(status);
  return { status, jobs: list.jobs, counts: list.counts };
}

const seenKey = "eventsSeen";

export default function Command() {
  const [view, setView] = useState("summary");
  const summary = usePromise(loadSummary, [], { execute: view === "summary" });
  const byState = usePromise(loadState, [view], { execute: view !== "summary" });
  const reload = () => (view === "summary" ? summary.revalidate() : byState.revalidate());
  const [seen, setSeen] = useState<number | null>(null);

  useEffect(() => {
    LocalStorage.getItem<number>(seenKey).then((v) => setSeen(typeof v === "number" ? v : 0));
  }, []);
  useEffect(() => {
    const id = setInterval(reload, 5000);
    return () => clearInterval(id);
  }, [view]);

  const error = view === "summary" ? summary.error : byState.error;
  const counts = summary.data?.counts ?? byState.data?.counts ?? {};
  const dropdown = (
    <List.Dropdown tooltip={t("絞り込み")} value={view} onChange={setView}>
      <List.Dropdown.Item title={t("まとめ")} value="summary" icon={Icon.List} />
      {states.map((s) => (
        <List.Dropdown.Item
          key={s}
          title={`${stateLabel(s)} ${counts[s] ?? 0}`}
          value={s}
          icon={{ source: Icon.CircleFilled, tintColor: bad.has(s) ? Color.Red : s === "running" ? Color.Blue : Color.Yellow }}
        />
      ))}
    </List.Dropdown>
  );

  if (error && !(view === "summary" ? summary.data : byState.data)) {
    const down = error instanceof DaemonError && error.down;
    return (
      <List searchBarAccessory={dropdown}>
        <List.EmptyView
          icon={Icon.ExclamationMark}
          title={down ? t("acron のデーモンにつながりません") : error.message}
          description={down ? `${error.message}. ${t("acron start で起動してください")}` : undefined}
          actions={
            <ActionPanel>
              <Action title={t("読み直す")} icon={Icon.ArrowClockwise} onAction={reload} />
            </ActionPanel>
          }
        />
      </List>
    );
  }

  if (view !== "summary") {
    const jobs = byState.data?.jobs ?? [];
    return (
      <List isLoading={byState.isLoading} searchBarAccessory={dropdown}>
        <List.EmptyView icon={Icon.CheckCircle} title={t("{state}のジョブはありません", { state: stateLabel(view) })} />
        {jobs.map((j) => (
          <List.Item
            key={j.name}
            icon={{ source: Icon.CircleFilled, tintColor: bad.has(j.state) ? Color.Red : Color.Blue }}
            title={j.name}
            subtitle={reason(j)}
            keywords={[...(j.tags ?? []), ...(j.groups ?? [])]}
            accessories={j.next_run_at ? [{ text: fmtTime(j.next_run_at), tooltip: rel(j.next_run_at) }] : []}
            actions={
              <JobActions
                j={j}
                show={<Action.Push title={t("ジョブを表示")} icon={Icon.Eye} target={<JobView name={j.name} done={reload} />} />}
                running={j.state === "running"}
                waiting={j.state === "queued" || j.state === "blocked"}
                done={reload}
              />
            }
          />
        ))}
      </List>
    );
  }

  const s = summary.data;
  const show = (name: string) => (
    <Action.Push title={t("ジョブを表示")} icon={Icon.Eye} target={<JobView name={name} done={reload} />} />
  );
  const openSummary = (
    <Action
      title={t("まとめを開く")}
      icon={Icon.AppWindowSidebarLeft}
      shortcut={{ modifiers: ["cmd", "shift"], key: "o" }}
      onAction={() => openDashboard("overview")}
    />
  );
  const lastEvent = s?.events.reduce((m, e) => Math.max(m, e.id), 0) ?? 0;
  const markSeen = (
    <Action
      title={t("確認済みにする")}
      icon={Icon.Checkmark}
      shortcut={{ modifiers: ["cmd", "shift"], key: "d" }}
      onAction={async () => {
        await LocalStorage.setItem(seenKey, lastEvent);
        setSeen(lastEvent);
      }}
    />
  );
  const q = s?.queue;
  const slots = (q?.groups ?? [])
    .filter((g) => g.in_use || (q?.queued ?? []).some((r) => (r.groups ?? []).includes(g.name)))
    .map((g) => `${g.name} ${g.in_use}/${g.max_concurrent}`)
    .join(" · ");
  const waiting = [...(q?.blocked ?? []), ...(q?.queued ?? [])];
  const warnings = [
    ...(s?.status.warnings ?? [])
      .filter((w) => w.kind === "scheduler_stalled")
      .map(() => ({ title: t("スケジューラが止まっています"), subtitle: t("acron restart で再起動してください") })),
    ...(s?.fileErrors
      ? [{ title: t("使えないジョブファイルが {n} 件あります", { n: s.fileErrors }), subtitle: t("ダッシュボードで直し方を確かめてください") }]
      : []),
  ];

  return (
    <List isLoading={summary.isLoading} searchBarAccessory={dropdown}>
      {warnings.map((w) => (
        <List.Item
          key={w.title}
          icon={{ source: Icon.ExclamationMark, tintColor: Color.Red }}
          title={w.title}
          subtitle={w.subtitle}
          actions={
            <ActionPanel>
              <Action title={t("ダッシュボードで開く")} icon={Icon.Globe} onAction={() => openDashboard("jobs")} />
            </ActionPanel>
          }
        />
      ))}
      <List.Section title={t("要対応")} subtitle={s ? `${s.attention.length}` : undefined}>
        {s?.attention.map((j) => (
          <List.Item
            key={`a-${j.name}`}
            icon={{ source: Icon.CircleFilled, tintColor: Color.Red, tooltip: stateLabel(j.state) }}
            title={j.name}
            subtitle={reason(j)}
            keywords={[...(j.tags ?? []), ...(j.groups ?? [])]}
            accessories={[{ tag: { value: stateLabel(j.state), color: Color.Red } }]}
            actions={
              <JobActions
                j={j}
                show={show(j.name)}
                waiting={j.state === "blocked"}
                done={reload}
                extra={openSummary}
              />
            }
          />
        ))}
      </List.Section>
      <List.Section title={t("実行中")} subtitle={s ? `${s.running.length}` : undefined}>
        {s?.running.map((r) => {
          const note = runningNote(r.started_at, r.du);
          const mid = r.du && !r.du.tentative ? r.du.median_seconds : 0;
          const to = mid ? new Date(r.started_at).getTime() + mid * 1000 : r.timeout_at ? new Date(r.timeout_at).getTime() : 0;
          const from = new Date(r.started_at).getTime();
          const progress = to > from ? Math.min(1, Math.max(0, (Date.now() - from) / (to - from))) : 0;
          return (
            <List.Item
              key={`r-${r.run_id}`}
              icon={to ? getProgressIcon(progress, Color.Blue) : { source: Icon.CircleFilled, tintColor: Color.Blue }}
              title={r.job}
              subtitle={elapsed(r.started_at)}
              accessories={note ? [{ text: { value: note.text, color: note.bad ? Color.Red : undefined } }] : []}
              actions={
                <JobActions
                  j={{ name: r.job, state: "running" }}
                  show={show(r.job)}
                  running
                  done={reload}
                  extra={openSummary}
                />
              }
            />
          );
        })}
      </List.Section>
      <List.Section title={t("待ち行列")} subtitle={s ? [`${waiting.length}`, slots].filter(Boolean).join(" · ") : undefined}>
        {waiting.map((r) => (
          <List.Item
            key={`q-${r.run_id}`}
            icon={{ source: Icon.Clock, tintColor: waitBad(r.wait?.kind) ? Color.Red : Color.Yellow }}
            title={r.job}
            subtitle={[elapsed(r.queued_at), deadlineText(r)].filter(Boolean).join(" · ")}
            accessories={[
              {
                tag: { value: waitLabel(r.wait?.kind), color: waitBad(r.wait?.kind) ? Color.Red : undefined },
                tooltip: r.reason,
              },
              ...(r.position ? [{ text: `#${r.position}` }] : []),
            ]}
            actions={
              <JobActions
                j={{ name: r.job, state: "queued" }}
                show={show(r.job)}
                waiting
                done={reload}
                extra={openSummary}
              />
            }
          />
        ))}
      </List.Section>
      <List.Section title={t("次の予定")} subtitle={s ? `${s.next.length}` : undefined}>
        {s?.next.map((j) => (
          <List.Item
            key={`n-${j.name}`}
            icon={Icon.Calendar}
            title={j.name}
            subtitle={j.schedule_text}
            keywords={[...(j.tags ?? []), ...(j.groups ?? [])]}
            accessories={[
              ...(j.usual_duration ? [{ text: usual(j.usual_duration), icon: Icon.Stopwatch }] : []),
              { text: fmtTime(j.next_run_at), tooltip: rel(j.next_run_at) },
            ]}
            actions={<JobActions j={j} show={show(j.name)} done={reload} extra={openSummary} />}
          />
        ))}
      </List.Section>
      <List.Section title={t("最近のお知らせ")} subtitle={s ? `${s.events.length}` : undefined}>
        {s?.events.map((e) => {
          const unread = seen !== null && e.id > seen;
          const color = trouble(e) ? Color.Red : plain(e) ? undefined : Color.Green;
          return (
            <List.Item
              key={`e-${e.id}`}
              icon={{ source: unread ? Icon.CircleFilled : Icon.Circle, tintColor: color }}
              title={e.job ?? e.text}
              subtitle={e.job ? e.text : undefined}
              keywords={[e.text]}
              accessories={[{ text: fmtTime(e.at), tooltip: rel(e.at) }]}
              actions={
                e.job ? (
                  <JobActions j={{ name: e.job, state: "" }} show={show(e.job)} done={reload} extra={markSeen} />
                ) : (
                  <ActionPanel>
                    {markSeen}
                    {openSummary}
                  </ActionPanel>
                )
              }
            />
          );
        })}
      </List.Section>
    </List>
  );
}

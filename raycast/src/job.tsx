// A job, with its latest run and the output of it.
import { Color, Detail } from "@raycast/api";
import { usePromise } from "@raycast/utils";
import { call, DaemonError, fmtTime, JobDetail, paren, rel, RunLog, stateLabel, statusLabel, t, usual } from "./acron";
import { JobActions } from "./actions";

// fence is a fence of backticks longer than any run of them in s, for a
// code block of Markdown that s cannot end.
function fence(s: string): string {
  const longest = Math.max(0, ...(s.match(/`+/g) ?? []).map((m) => m.length));
  return "`".repeat(Math.max(3, longest + 1));
}

// plainText takes the escapes of the terminal (colors) out of the output.
// eslint-disable-next-line no-control-regex
const plainText = (s: string) => s.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, "");

const stateColors: Record<string, Color> = {
  failing: Color.Red,
  blocked: Color.Red,
  overdue: Color.Red,
  running: Color.Blue,
  queued: Color.Yellow,
  ok: Color.Green,
  done: Color.Green,
};

export function JobView({ name, done }: { name: string; done: () => void }) {
  const { data, isLoading, error, revalidate } = usePromise(async (n: string) => {
    const [detail, log] = await Promise.all([
      call<JobDetail>("GET", `/api/jobs/${encodeURIComponent(n)}?runs=1`),
      call<RunLog>("GET", `/api/jobs/${encodeURIComponent(n)}/log?tail=16384`).catch((err) => {
        // A job that never ran has no output.
        if (err instanceof DaemonError && !err.down) return null;
        throw err;
      }),
    ]);
    return { detail, log };
  }, [name]);
  const reload = () => {
    revalidate();
    done();
  };
  const j = data?.detail.job;
  const log = data?.log;
  let markdown = `# ${name}\n\n`;
  if (error) markdown += `${error.message}\n`;
  if (j?.description) markdown += `${j.description}\n\n`;
  if (data && !log) markdown += t("まだ実行していません");
  if (log) {
    const out = plainText(log.output);
    const f = fence(out);
    markdown += `## ${t("出力")} · ${t("実行 #{id}", { id: log.run.id })} · ${statusLabel(log.run.status)} ${fmtTime(log.run.started_at)}\n\n`;
    if (log.truncated) markdown += `*${t("末尾だけを表示しています")}*\n\n`;
    markdown += out.trim() ? `${f}\n${out.replace(/\n$/, "")}\n${f}\n` : t("出力はありません");
  }
  const last = j?.last_run;
  return (
    <Detail
      isLoading={isLoading}
      navigationTitle={name}
      markdown={markdown}
      metadata={
        j && (
          <Detail.Metadata>
            <Detail.Metadata.TagList title={t("状態")}>
              <Detail.Metadata.TagList.Item text={stateLabel(j.state)} color={stateColors[j.state]} />
            </Detail.Metadata.TagList>
            {j.schedule_text && <Detail.Metadata.Label title={t("スケジュール")} text={j.schedule_text} />}
            {j.next_run_at && <Detail.Metadata.Label title={t("次回")} text={fmtTime(j.next_run_at) + paren(rel(j.next_run_at))} />}
            {last && (
              <Detail.Metadata.Label title={t("前回")} text={`${statusLabel(last.status)} ${fmtTime(last.started_at)}`} />
            )}
            {j.usual_duration && <Detail.Metadata.Label title={t("ふだんの実行時間")} text={usual(j.usual_duration)} />}
            {!!j.groups?.length && <Detail.Metadata.Label title={t("グループ")} text={j.groups.join(", ")} />}
            {!!j.tags?.length && (
              <Detail.Metadata.TagList title={t("タグ")}>
                {j.tags.map((tag) => (
                  <Detail.Metadata.TagList.Item key={tag} text={tag} />
                ))}
              </Detail.Metadata.TagList>
            )}
          </Detail.Metadata>
        )
      }
      actions={
        j && <JobActions j={j} running={j.state === "running"} waiting={j.state === "queued"} done={reload} />
      }
    />
  );
}

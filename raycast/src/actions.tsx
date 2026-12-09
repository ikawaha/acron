// What can be done to a job from the summary, as on the summary page of
// the dashboard: run it now, mark its failure as handled, stop its run or
// cancel its runs waiting, and open it in the dashboard.
import {
  Action,
  ActionPanel,
  Alert,
  confirmAlert,
  Form,
  Icon,
  open,
  showToast,
  Toast,
  useNavigation,
} from "@raycast/api";
import { ReactNode } from "react";
import { call, Job, Run, t } from "./acron";

// attempt runs f, and tells its failure in a toast.
export async function attempt(title: string, f: () => Promise<void>) {
  try {
    await f();
  } catch (err) {
    await showToast({ style: Toast.Style.Failure, title, message: err instanceof Error ? err.message : String(err) });
  }
}

const job = (name: string) => `/api/jobs/${encodeURIComponent(name)}`;

// openDashboard opens the dashboard at hash, logged in with a code the daemon
// gives over the socket, good for one use within a minute (as acron ui does).
export const openDashboard = (hash: string) =>
  attempt(t("開けません"), async () => {
    const c = await call<{ code: string; url: string }>("POST", "/local/login-code");
    await open(`${c.url}/login?code=${encodeURIComponent(c.code)}#${hash}`);
  });

export const runNow = (name: string, done: () => void) =>
  attempt(t("実行できません"), async () => {
    const r = await call<Run>("POST", `${job(name)}/run`);
    await showToast({ title: r.status === "queued" ? t("待ち行列で待っています") : t("実行を始めました"), message: name });
    done();
  });

// stop stops the run of a job going on (running is true) or cancels its runs
// waiting, after a confirmation.
export async function stop(name: string, running: boolean, done: () => void) {
  const ok = await confirmAlert({
    title: running
      ? t("「{name}」の実行中のものを止め、待っている実行を取り消しますか？", { name })
      : t("「{name}」の待っている実行を取り消しますか？", { name }),
    primaryAction: { title: running ? t("止める") : t("取り消す"), style: Alert.ActionStyle.Destructive },
  });
  if (!ok) return;
  await attempt(running ? t("止められません") : t("取り消せません"), async () => {
    await call("POST", `${job(name)}/cancel`);
    await showToast({ title: running ? t("止めました") : t("取り消しました"), message: name });
    done();
  });
}

// AckForm marks the failure of a job as handled, with a note of what was done.
export function AckForm({ name, done }: { name: string; done: () => void }) {
  const { pop } = useNavigation();
  return (
    <Form
      navigationTitle={`${t("対応済みにする")}: ${name}`}
      actions={
        <ActionPanel>
          <Action.SubmitForm
            title={t("対応済みにする")}
            icon={Icon.CheckCircle}
            onSubmit={(v: { note: string }) =>
              attempt(t("対応済みにできません"), async () => {
                const note = v.note.trim();
                await call("POST", `${job(name)}/acknowledge`, note ? { note } : {});
                await showToast({ title: t("対応済みにしました"), message: name });
                pop();
                done();
              })
            }
          />
        </ActionPanel>
      }
    >
      <Form.Description text={t("失敗に対応したことにします。ジョブは失敗のままですが、次にまた失敗するまで要対応に出ません。")} />
      <Form.TextArea id="note" title={t("メモ")} placeholder={t("何をしたか（任意）")} />
    </Form>
  );
}

// JobActions are the actions on a job. show is the action of Enter (to show
// the job), if any; running and waiting tell whether a run of it is going on
// or waits, for stop and cancel.
export function JobActions({
  j,
  show,
  running,
  waiting,
  done,
  extra,
}: {
  j: Pick<Job, "name" | "state" | "acknowledged">;
  show?: ReactNode;
  running?: boolean;
  waiting?: boolean;
  done: () => void;
  extra?: ReactNode;
}) {
  const busy = running || waiting || j.state === "running" || j.state === "queued";
  return (
    <ActionPanel>
      {show}
      <Action
        title={t("ダッシュボードで開く")}
        icon={Icon.Globe}
        shortcut={{ modifiers: ["cmd"], key: "o" }}
        onAction={() => openDashboard(`jobs/${encodeURIComponent(j.name)}`)}
      />
      {!busy && (
        <Action
          title={t("今すぐ実行")}
          icon={Icon.Play}
          shortcut={{ modifiers: ["cmd", "shift"], key: "r" }}
          onAction={() => runNow(j.name, done)}
        />
      )}
      {j.state === "failing" && !j.acknowledged && (
        <Action.Push
          title={t("対応済みにする")}
          icon={Icon.CheckCircle}
          shortcut={{ modifiers: ["cmd"], key: "d" }}
          target={<AckForm name={j.name} done={done} />}
        />
      )}
      {(running || waiting) && (
        <Action
          title={running ? t("止める") : t("取り消す")}
          icon={Icon.Stop}
          style={Action.Style.Destructive}
          shortcut={{ modifiers: ["ctrl"], key: "x" }}
          onAction={() => stop(j.name, !!running, done)}
        />
      )}
      {extra}
      <Action.CopyToClipboard
        title={t("ジョブ名をコピー")}
        content={j.name}
        shortcut={{ modifiers: ["cmd", "shift"], key: "c" }}
      />
      <Action
        title={t("読み直す")}
        icon={Icon.ArrowClockwise}
        shortcut={{ modifiers: ["cmd"], key: "r" }}
        onAction={done}
      />
    </ActionPanel>
  );
}

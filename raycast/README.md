# acron for Raycast

**Summary**: what the summary page of [acron](https://github.com/ikawaha/acron) shows, in Raycast (macOS).

- The jobs to see to (failed, blocked, overdue), with why
- The runs going on, with how long they have run and how long they usually take
- The queue: the runs waiting and why, and the slots of the groups
- The next runs, and the events of 24 hours
- In the dropdown, the jobs in a state (failed, blocked, overdue, running, queued)

It reads them again every 5 seconds while it is open, and speaks the language of the daemon (`lang`).

| Key | Action |
|---|---|
| Enter | Show the job: its latest run and the output |
| ⌘O | Open the job in the dashboard (logged in) |
| ⌘⇧O | Open the overview of the dashboard |
| ⌘⇧R | Run now |
| ⌘D | Mark the failure as handled, with a note |
| ⌃X | Stop the run going on, or cancel the runs waiting |
| ⌘⇧D | Mark the events as seen (on an event) |
| ⌘⇧C | Copy the name of the job |
| ⌘R | Reload |

It talks to the daemon over the socket in the data directory (`~/.acron/acron.sock`), as the CLI and the app do: no token and no login. The data directory is a preference, for a daemon with another `ACRON_HOME`. It refuses a data directory that is not yours or that others can open.

Import it with `acron raycast` (Node.js 22 or later), which `acron install` offers when Raycast is installed. To work on it: `npm install && npm run dev`.

License: AGPL-3.0-only, as acron. The Raycast Store takes extensions under MIT only, so this one is not in the Store, and `ray lint` refuses its license; `ray develop` and `ray build` take it.

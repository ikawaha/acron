# Start the scheduled tasks of ECS from acron (`contrib/ecs`)

This is a tool for acron to start the scheduled tasks that EventBridge runs on ECS (the definitions of [ecschedule](https://github.com/Songmu/ecschedule)). acron only decides when to start. ECS runs the task as before (the task definition, the resources, the secrets, the network and the logs stay as they are). You get the retries, the notifications, the timeline, the groups and the dashboard of acron. The AWS SDK is not in acron itself, but in a separate module.

```sh
cd contrib/ecs && go install .        # acron-ecs
acron-ecs import -o ./jobs ecschedule.yaml   # a job file for each rule
```

- `acron-ecs run --cluster C --task-definition TD [--launch-type FARGATE --subnet ... --security-group ...] [--env K=V] [--rule NAME] -- command ...`: starts one task (RunTask), watches it until it stops (DescribeTasks, every 10 seconds) and ends with the exit code of the container. It ends with 125 when ECS could not start the task, and when the task stopped with no exit code. When acron stops the run (a cancel, a timeout, the daemon stopping: SIGTERM), it stops the task too (StopTask), waits a little and ends with 143. `--rule` sets the `startedBy` of the task to `acron:<rule>` (to tell the tasks that acron started). The environment variables in `containerOverrides` of the rule go to the task as they are. The output has the ARN of the task and the page of the console (the logs of the task stay in CloudWatch Logs)
- `acron-ecs import [-o dir] [--only a,b] [--timeout 3h] [--bin acron-ecs] [--workdir /] [--tag ecs] [--include-disabled] [-f] ecschedule.yaml`: writes, for each rule, the file of a command job that runs `acron-ecs run`. It does not write disabled rules by default. It converts the schedules so that the times are the same as in EventBridge
  - `cron(minute hour day month weekday year)` (UTC) → the cron of acron (`timezone: UTC`): it drops the year field, changes the numbers of weekdays from 1-7 (Sunday is 1) to 0-6, and splits a range past its end (`21-13` in the hours) in two (`21-23,0-13`. If a side is one value alone, `23-11` → `23,0-11`)
  - The end of the month (`L`) is not in the cron of acron, so if the time is 15:00 UTC or later, it makes it the 1st of each month in Japan time (`timezone: Asia/Tokyo`). It tells you that it cannot convert any other `L`, `W`, `#`, a year or `rate(...)`
  - The templates of ecschedule `{{ must_env "X" }}` and `{{ env "X" "default" }}` become `"${X}"` and `"${X:-default}"`, which the shell fills in when the job runs. It lists the names of the variables used at the end, so pass them to the daemon and then to the job with `env.pass` in `config.yaml` (the `AWS_*` credentials of AWS too. You do not need them with the instance role of EC2)
  - After the `timeout` (3h by default), both the run and the task stop. `stop_grace` is 1m (to wait for the task to stop)
- If you enable the same rule in both EventBridge and acron, it starts twice. Set `disabled: true` in EventBridge for the rules you move
- Unlike EventBridge, if the next time comes while the previous run is still going, acron skips the next run (it does not start runs on top of each other)

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// ecsAPI is what run needs of ECS; tests give a fake.
type ecsAPI interface {
	RunTask(ctx context.Context, in *ecs.RunTaskInput, opts ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, opts ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	StopTask(ctx context.Context, in *ecs.StopTaskInput, opts ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
}

// task is the task to run: its definition, where, and the override of one
// container.
type task struct {
	Rule            string // the name of the schedule rule, for the startedBy of the task
	Region          string
	Cluster         string
	TaskDefinition  string
	LaunchType      string
	PlatformVersion string
	Group           string
	Subnets         []string
	SecurityGroups  []string
	AssignPublicIP  string
	Container       string
	Env             map[string]string
	Command         []string
	StartedBy       string
}

// runner runs a task and waits for it to stop.
type runner struct {
	api  ecsAPI
	out  io.Writer
	poll time.Duration // between two looks at the task
	// stopWait is how long it waits for the task to stop after asking to,
	// when the run is stopped.
	stopWait time.Duration
}

// Exit codes of acron-ecs run besides the one of the container.
const (
	exitNotStarted = 125 // ECS did not start the task, or it stopped with no exit code
	exitStopped    = 143 // the run was stopped (as SIGTERM would give)
)

// run starts t and waits until it stops, telling of it on r.out, and gives
// the exit code of its container. When stop is closed (acron stops the run,
// or its timeout comes), it stops the task and waits for it a little.
func (r *runner) run(ctx context.Context, t task, stop <-chan struct{}) (int, error) {
	in := &ecs.RunTaskInput{
		Cluster:        aws.String(t.Cluster),
		TaskDefinition: aws.String(t.TaskDefinition),
		Count:          aws.Int32(1),
		StartedBy:      aws.String(startedBy(t)),
	}
	if t.LaunchType != "" {
		in.LaunchType = types.LaunchType(strings.ToUpper(t.LaunchType))
	}
	if t.PlatformVersion != "" {
		in.PlatformVersion = aws.String(t.PlatformVersion)
	}
	if t.Group != "" {
		in.Group = aws.String(t.Group)
	}
	if len(t.Subnets) > 0 {
		vpc := &types.AwsVpcConfiguration{Subnets: t.Subnets, SecurityGroups: t.SecurityGroups}
		if t.AssignPublicIP != "" {
			vpc.AssignPublicIp = types.AssignPublicIp(strings.ToUpper(t.AssignPublicIP))
		}
		in.NetworkConfiguration = &types.NetworkConfiguration{AwsvpcConfiguration: vpc}
	}
	env := t.Env
	if len(t.Command) > 0 || len(env) > 0 {
		ov := types.ContainerOverride{Name: aws.String(t.Container), Command: t.Command}
		for _, k := range sortedKeys(env) {
			ov.Environment = append(ov.Environment, types.KeyValuePair{Name: aws.String(k), Value: aws.String(env[k])})
		}
		in.Overrides = &types.TaskOverride{ContainerOverrides: []types.ContainerOverride{ov}}
	}
	res, err := r.api.RunTask(ctx, in)
	if err != nil {
		return exitNotStarted, fmt.Errorf("run the task: %w", err)
	}
	if len(res.Tasks) == 0 {
		var reasons []string
		for _, f := range res.Failures {
			reasons = append(reasons, aws.ToString(f.Arn)+": "+aws.ToString(f.Reason)+" "+aws.ToString(f.Detail))
		}
		return exitNotStarted, fmt.Errorf("ECS did not start the task: %s", strings.Join(reasons, "; "))
	}
	arn := aws.ToString(res.Tasks[0].TaskArn)
	fmt.Fprintf(r.out, "acron-ecs: started %s\n", arn)
	if u := consoleURL(t.Region, t.Cluster, arn); u != "" {
		fmt.Fprintf(r.out, "acron-ecs: %s\n", u)
	}

	status := ""
	stopped := false
	var deadline <-chan time.Time
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	for {
		d, err := r.api.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(t.Cluster), Tasks: []string{arn}})
		switch {
		case err != nil:
			// A failure to look is not the end of the task: look again.
			fmt.Fprintf(r.out, "acron-ecs: describe the task: %v\n", err)
		case len(d.Tasks) == 0:
			fmt.Fprintf(r.out, "acron-ecs: the task is not found (%v)\n", failures(d.Failures))
		default:
			tk := d.Tasks[0]
			if s := aws.ToString(tk.LastStatus); s != status {
				status = s
				fmt.Fprintf(r.out, "acron-ecs: %s\n", s)
			}
			if status == "STOPPED" {
				return r.result(tk, t.Container, stopped)
			}
		}
		select {
		case <-tick.C:
		case <-stop:
			stop = nil // once
			stopped = true
			fmt.Fprintf(r.out, "acron-ecs: stopping the task\n")
			if _, err := r.api.StopTask(context.WithoutCancel(ctx), &ecs.StopTaskInput{
				Cluster: aws.String(t.Cluster), Task: aws.String(arn), Reason: aws.String("stopped by acron"),
			}); err != nil {
				fmt.Fprintf(r.out, "acron-ecs: stop the task: %v\n", err)
			}
			deadline = time.After(r.stopWait)
		case <-deadline:
			fmt.Fprintf(r.out, "acron-ecs: the task did not stop in %s; it stops on its own\n", r.stopWait)
			return exitStopped, nil
		case <-ctx.Done():
			return exitNotStarted, ctx.Err()
		}
	}
}

// result is the exit code of a stopped task: that of its container, or
// exitStopped when the run was stopped, or exitNotStarted with the reason
// when the container has none (it did not start, or was killed by ECS).
func (r *runner) result(tk types.Task, container string, stopped bool) (int, error) {
	reason := strings.TrimSpace(string(tk.StopCode) + " " + aws.ToString(tk.StoppedReason))
	var c *types.Container
	for i := range tk.Containers {
		if aws.ToString(tk.Containers[i].Name) == container {
			c = &tk.Containers[i]
		}
	}
	if c == nil && len(tk.Containers) == 1 {
		c = &tk.Containers[0]
	}
	if c != nil && c.ExitCode != nil {
		code := int(*c.ExitCode)
		fmt.Fprintf(r.out, "acron-ecs: the container %s exited with %d (%s)\n", aws.ToString(c.Name), code, reason)
		if code < 0 || code > 255 {
			code = exitNotStarted
		}
		if stopped && code == 0 {
			code = exitStopped
		}
		return code, nil
	}
	if stopped {
		return exitStopped, nil
	}
	detail := reason
	if c != nil && aws.ToString(c.Reason) != "" {
		detail += ": " + aws.ToString(c.Reason)
	}
	return exitNotStarted, errors.New("the task stopped with no exit code: " + detail)
}

// startedBy is the startedBy of the task (36 characters at most): acron and
// the rule, to find the tasks acron started.
func startedBy(t task) string {
	s := t.StartedBy
	if s == "" {
		s = "acron"
		if t.Rule != "" {
			s += ":" + t.Rule
		}
	}
	if len(s) > 36 {
		s = s[:36]
	}
	return s
}

// consoleURL is the page of the task in the console of AWS.
func consoleURL(region, cluster, arn string) string {
	i := strings.LastIndex(arn, "/")
	if region == "" || cluster == "" || i < 0 {
		return ""
	}
	return fmt.Sprintf("https://%s.console.aws.amazon.com/ecs/v2/clusters/%s/tasks/%s", region, cluster, arn[i+1:])
}

func failures(fs []types.Failure) string {
	var out []string
	for _, f := range fs {
		out = append(out, aws.ToString(f.Reason))
	}
	return strings.Join(out, ", ")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

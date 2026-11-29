package main

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// fakeECS starts a task that goes through statuses, one each look, and
// stops with exit code, or does not start at all (fail).
type fakeECS struct {
	mu       sync.Mutex
	in       *ecs.RunTaskInput
	statuses []string
	exit     *int32
	fail     string
	stopped  bool
	looks    int
}

const arn = "arn:aws:ecs:ap-northeast-1:123456789012:task/example/0123abcd"

func (f *fakeECS) RunTask(_ context.Context, in *ecs.RunTaskInput, _ ...func(*ecs.Options)) (*ecs.RunTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.in = in
	if f.fail != "" {
		return &ecs.RunTaskOutput{Failures: []types.Failure{{Reason: aws.String(f.fail)}}}, nil
	}
	return &ecs.RunTaskOutput{Tasks: []types.Task{{TaskArn: aws.String(arn)}}}, nil
}

func (f *fakeECS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.statuses[min(f.looks, len(f.statuses)-1)]
	f.looks++
	if f.stopped {
		s = "STOPPED"
	}
	tk := types.Task{TaskArn: aws.String(arn), LastStatus: aws.String(s)}
	if s == "STOPPED" {
		tk.StopCode = types.TaskStopCodeEssentialContainerExited
		tk.StoppedReason = aws.String("Essential container in task exited")
		tk.Containers = []types.Container{{Name: aws.String("app"), ExitCode: f.exit}}
	}
	return &ecs.DescribeTasksOutput{Tasks: []types.Task{tk}}, nil
}

func (f *fakeECS) StopTask(_ context.Context, in *ecs.StopTaskInput, _ ...func(*ecs.Options)) (*ecs.StopTaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	f.exit = aws.Int32(143)
	return &ecs.StopTaskOutput{}, nil
}

func newRunner(f *fakeECS) (*runner, *bytes.Buffer) {
	var out bytes.Buffer
	return &runner{api: f, out: &out, poll: time.Millisecond, stopWait: time.Second}, &out
}

var sampleTask = task{Rule: "nightly-report", Region: "ap-northeast-1", Cluster: "example", TaskDefinition: "example-batch", LaunchType: "fargate",
	Subnets: []string{"subnet-1"}, SecurityGroups: []string{"sg-1"}, Container: "app", Env: map[string]string{"MODE": "fast", "LEVEL": "2"},
	Command: []string{"/usr/local/bin/report", "--daily"}}

func TestRunExitCode(t *testing.T) {
	for _, code := range []int32{0, 3} {
		f := &fakeECS{statuses: []string{"PROVISIONING", "PENDING", "RUNNING", "RUNNING", "STOPPED"}, exit: aws.Int32(code)}
		r, out := newRunner(f)
		got, err := r.run(context.Background(), sampleTask, nil)
		if err != nil || got != int(code) {
			t.Fatalf("run = %d, %v; want %d\n%s", got, err, code, out)
		}
		for _, want := range []string{"started " + arn, "/ecs/v2/clusters/example/tasks/0123abcd", "PROVISIONING", "RUNNING", "STOPPED", "exited with"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("no %q in\n%s", want, out)
			}
		}
		if strings.Count(out.String(), "RUNNING\n") != 1 {
			t.Errorf("a status told more than once:\n%s", out)
		}
	}
	// What the task was started with.
	f := &fakeECS{statuses: []string{"STOPPED"}, exit: aws.Int32(0)}
	r, _ := newRunner(f)
	r.run(context.Background(), sampleTask, nil)
	in := f.in
	ov := in.Overrides.ContainerOverrides[0]
	if aws.ToString(in.Cluster) != "example" || aws.ToString(in.TaskDefinition) != "example-batch" || in.LaunchType != types.LaunchTypeFargate ||
		aws.ToString(in.StartedBy) != "acron:nightly-report" || in.NetworkConfiguration.AwsvpcConfiguration.Subnets[0] != "subnet-1" ||
		aws.ToString(ov.Name) != "app" || strings.Join(ov.Command, " ") != "/usr/local/bin/report --daily" || len(ov.Environment) != 2 ||
		aws.ToString(ov.Environment[0].Name) != "LEVEL" || aws.ToString(ov.Environment[0].Value) != "2" {
		t.Errorf("RunTask with %+v, override %+v", in, ov)
	}
}

func TestRunNotStarted(t *testing.T) {
	f := &fakeECS{fail: "RESOURCE:MEMORY"}
	r, _ := newRunner(f)
	if code, err := r.run(context.Background(), sampleTask, nil); code != exitNotStarted || err == nil || !strings.Contains(err.Error(), "RESOURCE:MEMORY") {
		t.Errorf("run = %d, %v", code, err)
	}
	// Stopped with no exit code: the container never ran.
	f = &fakeECS{statuses: []string{"PENDING", "STOPPED"}}
	r, _ = newRunner(f)
	if code, err := r.run(context.Background(), sampleTask, nil); code != exitNotStarted || err == nil || !strings.Contains(err.Error(), "no exit code") {
		t.Errorf("run = %d, %v", code, err)
	}
}

func TestRunStopped(t *testing.T) {
	f := &fakeECS{statuses: []string{"RUNNING"}}
	r, out := newRunner(f)
	stop := make(chan struct{})
	go func() { time.Sleep(20 * time.Millisecond); close(stop) }()
	code, err := r.run(context.Background(), sampleTask, stop)
	if err != nil || code != exitStopped || !f.stopped || !strings.Contains(out.String(), "stopping the task") {
		t.Errorf("run = %d, %v, stopped %v\n%s", code, err, f.stopped, out)
	}
}

func TestStartedBy(t *testing.T) {
	if s := startedBy(task{Rule: strings.Repeat("r", 50)}); len(s) != 36 {
		t.Errorf("startedBy = %q", s)
	}
	if s := startedBy(task{StartedBy: "me"}); s != "me" {
		t.Errorf("startedBy = %q", s)
	}
}

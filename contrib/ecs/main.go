// Command acron-ecs lets acron start the scheduled tasks of ECS in place of
// EventBridge: acron keeps the time, and ECS runs the tasks as before.
//
//	acron-ecs run --cluster C --task-definition TD [flags] [-- command ...]
//	    runs a task, waits until it stops and exits with the exit code of
//	    its container: the command of a job of acron
//	acron-ecs import [-o dir] [flags] ecschedule.yaml
//	    writes a job file of acron for each rule of a configuration of
//	    ecschedule, whose command is acron-ecs run
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/ikawaha/acron/contrib/ecs/ecschedule"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	code := 0
	switch os.Args[1] {
	case "run":
		code, err = cmdRun(os.Args[2:])
	case "import":
		err = cmdImport(os.Args[2:])
		if err != nil {
			code = 1
		}
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "acron-ecs:", err)
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  acron-ecs run --cluster C --task-definition TD [flags] [-- command ...]
  acron-ecs import [-o dir] [flags] ecschedule.yaml`)
	os.Exit(2)
}

// list is a flag that may be given more than once.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func cmdRun(args []string) (int, error) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var t task
	var subnets, groups, env list
	fs.StringVar(&t.Rule, "rule", "", "the name of the schedule rule, for the startedBy of the task (acron:<rule>)")
	fs.StringVar(&t.Region, "region", "", "the region (default: that of the AWS configuration)")
	fs.StringVar(&t.Cluster, "cluster", "", "the cluster")
	fs.StringVar(&t.TaskDefinition, "task-definition", "", "the task definition (family, family:revision or ARN)")
	fs.StringVar(&t.LaunchType, "launch-type", "", "FARGATE, EC2 or EXTERNAL")
	fs.StringVar(&t.PlatformVersion, "platform-version", "", "the platform version of Fargate")
	fs.StringVar(&t.Group, "group", "", "the task group")
	fs.Var(&subnets, "subnet", "a subnet of the awsvpc network (again for more)")
	fs.Var(&groups, "security-group", "a security group of the awsvpc network (again for more)")
	fs.StringVar(&t.AssignPublicIP, "assign-public-ip", "", "ENABLED or DISABLED")
	fs.StringVar(&t.Container, "container", "app", "the container to override, whose exit code is the result")
	fs.Var(&env, "env", "KEY=VALUE for the container (again for more)")
	fs.StringVar(&t.StartedBy, "started-by", "", "the startedBy of the task (default: acron:<rule>)")
	poll := fs.Duration("poll", 10*time.Second, "how often to look at the task")
	stopWait := fs.Duration("stop-wait", 50*time.Second, "how long to wait for the task to stop once stopped (under stop_grace of the job)")
	fs.Parse(args)
	if t.Cluster == "" || t.TaskDefinition == "" {
		return 2, fmt.Errorf("give --cluster and --task-definition")
	}
	t.Subnets, t.SecurityGroups, t.Command = subnets, groups, fs.Args()
	t.Env = map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return 2, fmt.Errorf("--env %q: give KEY=VALUE", kv)
		}
		t.Env[k] = v
	}

	ctx := context.Background()
	var opts []func(*config.LoadOptions) error
	if t.Region != "" {
		opts = append(opts, config.WithRegion(t.Region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return exitNotStarted, fmt.Errorf("the AWS configuration: %w", err)
	}
	if t.Region == "" {
		t.Region = cfg.Region
	}
	// acron stops a run with SIGTERM (cancel, timeout, pause with stop, the
	// daemon stopping): the task is stopped too.
	stop := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() { <-sig; close(stop) }()
	r := &runner{api: ecs.NewFromConfig(cfg), out: os.Stdout, poll: *poll, stopWait: *stopWait}
	return r.run(ctx, t, stop)
}

func cmdImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	out := fs.String("o", ".", "the directory to write the job files to")
	only := fs.String("only", "", "the rules to convert, comma separated (default: all)")
	withDisabled := fs.Bool("include-disabled", false, "convert the disabled rules too (pause their jobs after)")
	var o ecschedule.Options
	var tags list
	fs.StringVar(&o.Bin, "bin", "acron-ecs", "the acron-ecs the jobs run (in the PATH of the daemon, or a path)")
	fs.StringVar(&o.Workdir, "workdir", "/", "the workdir of the jobs")
	fs.StringVar(&o.Timeout, "timeout", "3h", "the timeout of the jobs: the run, and its task, stop past it")
	fs.Var(&tags, "tag", "a tag of the jobs (again for more; default: ecs)")
	force := fs.Bool("f", false, "overwrite job files that exist")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("give one ecschedule.yaml")
	}
	o.Tags = tags
	if len(o.Tags) == 0 {
		o.Tags = []string{"ecs"}
	}
	b, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	c, vars, err := ecschedule.Parse(b)
	if err != nil {
		return fmt.Errorf("%s: %w", fs.Arg(0), err)
	}
	want := map[string]bool{}
	for _, n := range strings.Split(*only, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	written, skipped, failed := 0, 0, 0
	for _, r := range c.Rules {
		if len(want) > 0 && !want[r.Name] {
			continue
		}
		delete(want, r.Name)
		if r.Disabled && !*withDisabled {
			skipped++
			fmt.Printf("skip  %s: disabled\n", r.Name)
			continue
		}
		name, file, err := ecschedule.Job(c, r, o)
		if err != nil {
			failed++
			fmt.Printf("fail  %v\n", err)
			continue
		}
		path := filepath.Join(*out, name+".yaml")
		flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if *force {
			flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		}
		f, err := os.OpenFile(path, flags, 0o644)
		if err != nil {
			failed++
			fmt.Printf("fail  %s: %v\n", r.Name, err)
			continue
		}
		_, err = f.Write(file)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		written++
		fmt.Printf("write %s\n", path)
	}
	for n := range want {
		failed++
		fmt.Printf("fail  %s: no such rule\n", n)
	}
	fmt.Printf("%d written, %d skipped, %d failed\n", written, skipped, failed)
	if len(vars) > 0 {
		sort.Strings(vars)
		fmt.Printf("\nThe jobs read these variables of the environment when they run; give them to the daemon and pass them to the jobs\n(env.pass in ~/.acron/config.yaml), with those of the AWS credentials (AWS_*):\n  %s\n", strings.Join(vars, ", "))
	}
	if failed > 0 {
		return fmt.Errorf("%d rules not converted", failed)
	}
	return nil
}

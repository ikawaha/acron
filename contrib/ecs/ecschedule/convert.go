package ecschedule

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config is a configuration of ecschedule (ecschedule.yaml), as far as the
// scheduled tasks of ECS on Fargate or EC2 go.
type Config struct {
	Region  string `yaml:"region"`
	Cluster string `yaml:"cluster"`
	Role    string `yaml:"role"`
	Rules   []Rule `yaml:"rules"`
}

// Rule is a rule of ecschedule: a schedule of EventBridge and the task it runs.
type Rule struct {
	Name                 string              `yaml:"name"`
	Description          string              `yaml:"description"`
	ScheduleExpression   string              `yaml:"scheduleExpression"`
	Disabled             bool                `yaml:"disabled"`
	TaskDefinition       string              `yaml:"taskDefinition"`
	LaunchType           string              `yaml:"launch_type"`
	PlatformVersion      string              `yaml:"platform_version"`
	Group                string              `yaml:"group"`
	Count                int                 `yaml:"taskCount"`
	NetworkConfiguration *NetworkConfig      `yaml:"network_configuration"`
	ContainerOverrides   []ContainerOverride `yaml:"containerOverrides"`
}

// NetworkConfig is the network of an awsvpc task.
type NetworkConfig struct {
	AwsVpc struct {
		Subnets        []string `yaml:"subnets"`
		SecurityGroups []string `yaml:"security_groups"`
		AssignPublicIP string   `yaml:"assign_public_ip"`
	} `yaml:"aws_vpc_configuration"`
}

// ContainerOverride overrides the command and the environment of a container.
type ContainerOverride struct {
	Name        string            `yaml:"name"`
	Command     []string          `yaml:"command"`
	Environment map[string]string `yaml:"environment"`
}

// The template functions of ecschedule that Parse takes: they read the
// environment, which acron-ecs run reads when the job runs.
var (
	mustEnv  = regexp.MustCompile(`\{\{\s*must_env\s+"([A-Za-z_][A-Za-z0-9_]*)"\s*\}\}`)
	envDef   = regexp.MustCompile(`\{\{\s*env\s+"([A-Za-z_][A-Za-z0-9_]*)"\s+"([^"]*)"\s*\}\}`)
	envPlain = regexp.MustCompile(`\{\{\s*env\s+"([A-Za-z_][A-Za-z0-9_]*)"\s*\}\}`)
	anyTmpl  = regexp.MustCompile(`\{\{[^}]*\}\}`)
)

// Parse reads a configuration of ecschedule. Its templates must_env "X" and
// env "X" ["default"] become ${X} and ${X:-default}, which the shell of the
// job fills in when it runs; the variables they name are returned, sorted.
// Other templates are refused.
func Parse(b []byte) (*Config, []string, error) {
	vars := map[string]bool{}
	s := mustEnv.ReplaceAllStringFunc(string(b), func(m string) string {
		v := mustEnv.FindStringSubmatch(m)[1]
		vars[v] = true
		return "${" + v + "}"
	})
	s = envDef.ReplaceAllStringFunc(s, func(m string) string {
		sub := envDef.FindStringSubmatch(m)
		vars[sub[1]] = true
		return "${" + sub[1] + ":-" + sub[2] + "}"
	})
	s = envPlain.ReplaceAllStringFunc(s, func(m string) string {
		v := envPlain.FindStringSubmatch(m)[1]
		vars[v] = true
		return "${" + v + "}"
	})
	if t := anyTmpl.FindString(s); t != "" {
		return nil, nil, fmt.Errorf("the template %s is not one of must_env and env", t)
	}
	var c Config
	if err := yaml.Unmarshal([]byte(s), &c); err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(vars))
	for v := range vars {
		names = append(names, v)
	}
	sort.Strings(names)
	return &c, names, nil
}

// Options are how the job files are written.
type Options struct {
	Bin       string // the command that runs a task and waits: acron-ecs run
	Workdir   string // the workdir of the jobs: an absolute directory, / by default
	Timeout   string // the timeout of the jobs, such as 3h
	Tags      []string
	Container string // the container whose exit code is the result, when the rule overrides none: app by default
}

// JobFile is a job file of acron, in the order of the fields of a job file.
type JobFile struct {
	Description string      `yaml:"description,omitempty"`
	Kind        string      `yaml:"kind"`
	Tags        []string    `yaml:"tags,omitempty,flow"`
	Workdir     string      `yaml:"workdir"`
	Command     string      `yaml:"command"`
	Schedule    JobSchedule `yaml:"schedule,flow"`
	Timeout     string      `yaml:"timeout,omitempty"`
	StopGrace   string      `yaml:"stop_grace,omitempty"`
}

// JobSchedule is the schedule of a job file: a cron in a time zone.
type JobSchedule struct {
	Type     string `yaml:"type"`
	Expr     string `yaml:"expr"`
	Timezone string `yaml:"timezone"`
}

var jobName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Job is the job file of acron for rule r of c: a command job that starts
// its task with acron-ecs run at the times of its schedule.
func Job(c *Config, r Rule, o Options) (name string, file []byte, err error) {
	name = strings.ToLower(r.Name)
	if !jobName.MatchString(name) {
		return "", nil, fmt.Errorf("rule %q: not a name of a job of acron (^[a-z0-9][a-z0-9_-]{0,63}$)", r.Name)
	}
	cron, err := ConvertCron(r.ScheduleExpression)
	if err != nil {
		return "", nil, fmt.Errorf("rule %q: %w", r.Name, err)
	}
	if r.TaskDefinition == "" {
		return "", nil, fmt.Errorf("rule %q: no taskDefinition", r.Name)
	}
	if r.Count > 1 {
		return "", nil, fmt.Errorf("rule %q: taskCount %d: acron-ecs run starts one task", r.Name, r.Count)
	}
	if len(r.ContainerOverrides) > 1 {
		return "", nil, fmt.Errorf("rule %q: %d container overrides: acron-ecs run overrides one container", r.Name, len(r.ContainerOverrides))
	}
	bin := o.Bin
	if bin == "" {
		bin = "acron-ecs"
	}
	args := []string{bin, "run", "--rule", r.Name}
	flag := func(k, v string) {
		if v != "" {
			args = append(args, "--"+k, quote(v))
		}
	}
	flag("region", c.Region)
	flag("cluster", c.Cluster)
	flag("task-definition", r.TaskDefinition)
	flag("launch-type", r.LaunchType)
	flag("platform-version", r.PlatformVersion)
	flag("group", r.Group)
	if n := r.NetworkConfiguration; n != nil {
		for _, s := range n.AwsVpc.Subnets {
			flag("subnet", s)
		}
		for _, g := range n.AwsVpc.SecurityGroups {
			flag("security-group", g)
		}
		flag("assign-public-ip", n.AwsVpc.AssignPublicIP)
	}
	container := o.Container
	if container == "" {
		container = "app"
	}
	var command []string
	if len(r.ContainerOverrides) == 1 {
		ov := r.ContainerOverrides[0]
		if ov.Name != "" {
			container = ov.Name
		}
		keys := make([]string, 0, len(ov.Environment))
		for k := range ov.Environment {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			flag("env", k+"="+ov.Environment[k])
		}
		command = ov.Command
	}
	flag("container", container)
	if len(command) > 0 {
		args = append(args, "--")
		for _, a := range command {
			args = append(args, quote(a))
		}
	}
	desc := r.Description
	if desc == "" {
		desc = r.Name
	}
	workdir := o.Workdir
	if workdir == "" {
		workdir = "/"
	}
	j := JobFile{
		Description: desc + " (ECS: " + r.ScheduleExpression + ")",
		Kind:        "command",
		Tags:        o.Tags,
		Workdir:     workdir,
		Command:     strings.Join(args, " "),
		Schedule:    JobSchedule{Type: "cron", Expr: cron.Expr, Timezone: cron.Timezone},
		Timeout:     o.Timeout,
		// Stopping a run stops its task, and waits for it a little.
		StopGrace: "1m",
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(j); err != nil {
		return "", nil, err
	}
	return name, buf.Bytes(), nil
}

// quote puts s in single quotes for the shell, but for the ${X} of the
// environment (Parse), which stay outside the single quotes, in double
// quotes, so that the shell fills them in.
func quote(s string) string {
	var b strings.Builder
	rest := s
	for rest != "" {
		i := strings.Index(rest, "${")
		if i < 0 {
			b.WriteString(singleQuote(rest))
			break
		}
		j := strings.Index(rest[i:], "}")
		if j < 0 {
			b.WriteString(singleQuote(rest))
			break
		}
		if i > 0 {
			b.WriteString(singleQuote(rest[:i]))
		}
		b.WriteString(`"` + rest[i:i+j+1] + `"`)
		rest = rest[i+j+1:]
	}
	if b.Len() == 0 {
		return "''"
	}
	return b.String()
}

func singleQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=,@%+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

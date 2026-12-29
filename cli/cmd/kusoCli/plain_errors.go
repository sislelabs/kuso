package kusoCli

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// plainRule turns a Kubernetes message into a sentence, and says what to
// run next. next takes the project and service; "" when the rule has no
// command or the failed command named neither.
type plainRule struct {
	re   *regexp.Regexp
	say  string
	next func(project, service string) string
}

func onService(format string) func(string, string) string {
	return func(project, service string) string {
		if project == "" || service == "" {
			return ""
		}
		return fmt.Sprintf(format, project, service)
	}
}

func always(cmd string) func(string, string) string {
	return func(string, string) string { return cmd }
}

// roomHint is where an unschedulable pod's cause shows: the scheduler
// counts requests, which kuso node list shows next to live use.
func roomHint(project, service string) string {
	if project == "" || service == "" {
		return "kuso node list (the reserved columns count, not the used ones)"
	}
	return fmt.Sprintf("kuso node list (the reserved columns count, not the used ones), or ask for less: kuso service set %s %s --size <preset>", project, service)
}

// unreachableRE: the address answers with a refusal, or not at all (a
// blackholed IP ends in i/o timeout after the dial timeout).
var (
	unreachableRE = regexp.MustCompile(`dial tcp [^ ]+: (connect: connection refused|i/o timeout|connect: no route to host|connect: network is unreachable)|no such host`)
	requestURLRE  = regexp.MustCompile(`"(https?://[^/"]+)`)
)

var plainRules = []plainRule{
	{regexp.MustCompile(`CrashLoopBackOff|Back-off restarting failed container`), "the app keeps crashing on start",
		onService("kuso service crash %s %s")},
	{regexp.MustCompile(`OOMKilled`), "the app ran out of memory and was stopped",
		onService("kuso service metrics %s %s, then give it more with: kuso service set %[1]s %[2]s --size <preset>")},
	{regexp.MustCompile(`ImagePullBackOff|ErrImagePull|InvalidImageName|manifest unknown`), "the server can't download the app's image",
		onService("kuso build list %s %s")},
	// Before the room rule: the scheduler's text comes along with it.
	{regexp.MustCompile(`The image is built for [a-z0-9 ]+, and `), "no server has the CPU type the image was built for",
		func(_, _ string) string { return "kuso node list (Arch is each server's CPU type)" }},
	{regexp.MustCompile(`Unschedulable|\d+/\d+ nodes are available|Insufficient (cpu|memory)`), "no server has room to run it",
		roomHint},
	{regexp.MustCompile(`the object has been modified; please apply your changes to the latest version`), "it was changed by something else at the same moment; run the command again",
		nil},
	{regexp.MustCompile(`forbidden: User "system:serviceaccount:[^"]*"`), "the kuso server isn't allowed to do this on the cluster; an admin has to grant it (see kuso health)",
		nil},
}

// callRules are about the call to kuso itself. An error kuso answered with
// can say the same of something behind it, so they don't apply to one.
var callRules = []plainRule{
	{unreachableRE, "the kuso server can't be reached",
		always("kuso doctor")},
	{regexp.MustCompile(`context deadline exceeded|Client\.Timeout exceeded`), "the kuso server didn't answer in time",
		always("kuso doctor")},
}

// plainError is what the terminal shows for err: the message, with a plain
// sentence ahead of any Kubernetes term in it and the command to run next.
// -o json keeps the raw message.
func plainError(err error, project, service string) string {
	msg := err.Error()
	rules := plainRules
	if !errors.As(err, new(*apiError)) {
		rules = slices.Concat(plainRules, callRules)
	}
	for _, r := range rules {
		if !r.re.MatchString(msg) {
			continue
		}
		say := r.say
		if r.re == unreachableRE {
			if m := requestURLRE.FindStringSubmatch(msg); m != nil {
				say = "can't reach kuso at " + m[1]
			}
		}
		out := say + " (" + strings.TrimSpace(msg) + ")"
		if r.next != nil {
			if next := r.next(project, service); next != "" && !strings.Contains(msg, next) {
				out += "\n  next: " + next
			}
		}
		return out
	}
	return msg
}

// failedTarget is the project and service the failed command named.
func failedTarget(cmd *cobra.Command) (project, service string) {
	if cmd == nil {
		return "", ""
	}
	args := cmd.Flags().Args()
	fields := strings.Fields(cmd.Use)
	if len(args) > 0 && len(fields) > 1 && fields[1] == "<project>" {
		project = args[0]
	}
	i := serviceArgIndex(cmd, args)
	if i < 0 {
		return project, ""
	}
	service = args[i]
	env, _ := cmd.Flags().GetString("env")
	if t := envCopyTarget; t != nil && (service == t.name || service == t.base) {
		service, env = t.base, t.group
	}
	if env != "" && env != "production" {
		service += " --env " + env
	}
	return project, service
}

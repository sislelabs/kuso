package nodejoin

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"k8s.io/client-go/kubernetes"
)

// k3sVersionRE matches a k3s release tag ("v1.35.4+k3s1"), the form both
// the apiserver's gitVersion and INSTALL_K3S_VERSION use.
var k3sVersionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+\+k3s[0-9]+$`)

// The k3s install script runs as root with the join token in its
// environment, so it is a pinned release's script, checked against its
// sha256. It installs any k3s version. Bump together with hack/install.sh.
const (
	K3sInstallerURL    = "https://raw.githubusercontent.com/k3s-io/k3s/v1.36.6%2Bk3s1/install.sh"
	K3sInstallerSHA256 = "46177d4c99440b4c0311b67233823a8e8a2fc09693f6c89af1a7161e152fbfad"
)

// PinnableK3sVersion returns gitVersion when it is a k3s release tag, else
// "" (non-k3s apiserver or unknown), meaning "leave the install unpinned".
func PinnableK3sVersion(gitVersion string) string {
	if k3sVersionRE.MatchString(gitVersion) {
		return gitVersion
	}
	return ""
}

// ServerK3sVersion is the apiserver's gitVersion, or "" when it can't be
// read (the join then proceeds unpinned rather than failing).
func ServerK3sVersion(cs kubernetes.Interface) string {
	if cs == nil {
		return ""
	}
	v, err := cs.Discovery().ServerVersion()
	if err != nil || v == nil {
		return ""
	}
	return PinnableK3sVersion(v.GitVersion)
}

// BuildInstallCommand returns the canonical k3s-agent install one-liner
// that both the SSH-driven Join() and the pull-mode bootstrap script
// run on the new VM. Single source of truth so the two flows can't
// drift on flag construction. Labels are emitted in sorted-key order
// so the output is stable for tests and so the same input always
// produces the same install command (helps with replay/audit).
//
// Inputs are escaped via shEscape — callers can pass user-controlled
// labels without worrying about quote injection breaking the shell
// pipe.
//
// k3sVersion is the control plane's version (apiserver gitVersion). When
// it's a k3s tag the agent installs exactly that release: unpinned, the
// installer takes the stable channel, and a kubelet newer than the
// apiserver is outside the Kubernetes version-skew policy.
func BuildInstallCommand(k3sURL, k3sToken string, labels map[string]string, nodeName, k3sVersion string) string {
	flags := buildAgentFlags(labels, nodeName)
	execArg := "agent"
	if flags != "" {
		execArg = "agent " + flags
	}
	// `unset HISTFILE` keeps the K3S_TOKEN out of an interactive shell's
	// history file when an operator pastes this manually.
	//
	// We deliberately do NOT use `set +o history` here: dash (the default
	// /bin/sh on Debian/Ubuntu) treats `set [+-]o history` as an *illegal
	// option*, which is a POSIX "special builtin" error that exits the
	// shell immediately — it bypasses `|| true` and even `2>/dev/null`
	// can't save it (the redirect hides the message, not the exit). Since
	// the bootstrap runs this via `sh -c "$INSTALL_CMD"`, an unguarded
	// `set` failure aborted the whole install before curl ran. History is
	// off in a non-interactive shell anyway, so `unset HISTFILE` alone is
	// sufficient.
	pin := ""
	if v := PinnableK3sVersion(k3sVersion); v != "" {
		pin = " INSTALL_K3S_VERSION=" + shEscape(v)
	}
	return fmt.Sprintf(
		`unset HISTFILE; %s && %s && k3si="$(mktemp)" && curl -fsSL --retry 3 %s -o "$k3si" && `+
			`echo "%s  $k3si" | sha256sum -c - >/dev/null && `+
			`K3S_URL=%s K3S_TOKEN=%s%s INSTALL_K3S_EXEC=%s sh "$k3si"`,
		systemReservedCmd(kubeletConfDir, "/proc/meminfo"), agentGoMemoryCmd(agentUnitDropInDir),
		shEscape(K3sInstallerURL), K3sInstallerSHA256,
		shEscape(k3sURL), shEscape(k3sToken), pin, shEscape(execArg),
	)
}

const kubeletConfDir = "/var/lib/rancher/k3s/agent/etc/kubelet.conf.d"

const agentUnitDropInDir = "/etc/systemd/system/k3s-agent.service.d"

// agentGoMemoryCmd writes a systemd drop-in that tunes the Go GC of the
// k3s agent and the containerd it spawns (which inherits the env). On
// defaults each holds roughly twice its live heap; GOGC=50 plus a soft
// cap cut the agent's anon memory from ~610Mi to ~430Mi on live nodes.
// Written before the installer so its first start picks it up.
func agentGoMemoryCmd(dir string) string {
	f := shEscape(dir + "/20-go-memory.conf")
	return `s=; [ "$(id -u)" = 0 ] || s=sudo; ` +
		`if [ ! -e ` + f + ` ]; then $s mkdir -p ` + shEscape(dir) + ` && ` +
		`printf '[Service]\nEnvironment=GOGC=50\nEnvironment=GOMEMLIMIT=400MiB\n' | $s tee ` + f + ` >/dev/null; fi`
}

// systemReservedCmd writes a kubelet drop-in that keeps memory back from
// pods for the OS, the k3s agent and containerd: 384Mi + 1/32 of RAM,
// 512Mi to 768Mi. Without it allocatable == capacity and the scheduler
// fills the memory those processes use. Agent twin of install.sh's
// system_reserved_mib. A node that already has the file keeps it.
func systemReservedCmd(dir, meminfo string) string {
	f := shEscape(dir + "/50-kuso-system-reserved.conf")
	return `s=; [ "$(id -u)" = 0 ] || s=sudo; ` +
		`if [ ! -e ` + f + ` ]; then ` +
		`m=$(awk '/^MemTotal:/ { print int($2 / 1024) }' ` + shEscape(meminfo) + `); r=$((384 + ${m:-0} / 32)); ` +
		`if [ "$r" -lt 512 ]; then r=512; fi; if [ "$r" -gt 768 ]; then r=768; fi; ` +
		`$s mkdir -p ` + shEscape(dir) + ` && ` +
		`printf 'apiVersion: kubelet.config.k8s.io/v1beta1\nkind: KubeletConfiguration\nsystemReserved:\n  memory: %sMi\n' "$r" | $s tee ` + f + ` >/dev/null; fi`
}

func buildAgentFlags(labels map[string]string, nodeName string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	flags := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		flags = append(flags, fmt.Sprintf("--node-label %s=%s", shEscape(k), shEscape(labels[k])))
	}
	if nodeName != "" {
		flags = append(flags, "--node-name "+shEscape(nodeName))
	}
	return strings.Join(flags, " ")
}

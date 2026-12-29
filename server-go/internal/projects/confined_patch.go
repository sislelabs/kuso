package projects

import (
	"reflect"
	"sort"
	"strings"
)

// confinedPatchFields says for every field of PatchServiceRequest whether
// access limited to environments may change it on a service that runs only
// in them. A host claim, a disk, the network reach and where pods land affect
// more than those pods; what code runs is gated by ExecPatchFields.
var confinedPatchFields = map[string]bool{
	"Port": true, "Healthcheck": true, "TCPLiveness": true, "StopGraceSeconds": true, "Scale": true, "Sleep": true, "Resources": true,
	"DisplayName": true, "RequestLimits": true, "Uptime": true, "Verify": true, "AutoDeployPaused": true, "WaitForCI": true,
	"Image": true, "Command": true, "Release": true, "PublicEnv": true, "Files": true, "BuildArgs": true, "Dockerfile": true, "WatchPaths": true,

	"Domains": false, "Internal": false, "Runtime": false, "PrivateEgress": false, "PlatformAPIEgress": false, "Stopped": false,
	"Placement": false, "Volumes": false, "Repo": false, "PrivateSubmodules": false, "Previews": false, "DependencyUpdates": false, "Static": false, "Buildpacks": false,
	"SnapshotBeforeDeploy": false, "StrictBuildSecrets": false, "SecurityContext": false,
}

// ConfinedPatchRefused lists the fields of req that access limited to
// environments may not change.
func ConfinedPatchRefused(req PatchServiceRequest) []string {
	var out []string
	v := reflect.ValueOf(req)
	for i := range v.NumField() {
		f := v.Type().Field(i)
		if v.Field(i).IsZero() || confinedPatchFields[f.Name] {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

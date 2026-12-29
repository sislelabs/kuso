package projects

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"kuso/server/internal/kube"
)

// inversePatch is the patch that puts back what req is about to change on
// a service with spec cur. ok is false when an earlier value can't be
// stored: build args can be credentials and revisions are readable by
// viewers.
func inversePatch(req PatchServiceRequest, cur kube.KusoServiceSpec) (PatchServiceRequest, bool) {
	var out PatchServiceRequest
	if req.DisplayName != nil {
		out.DisplayName = new(cur.DisplayName)
	}
	if req.Port != nil {
		port := cur.Port
		if port == 0 {
			port = defaultServicePort
		}
		out.Port = &port
	}
	if req.Runtime != nil {
		out.Runtime = new(cur.Runtime)
	}
	if req.Domains != nil {
		doms := serviceDomains(cur.Domains)
		out.Domains = &doms
	}
	if req.Internal != nil {
		out.Internal = new(cur.Internal)
	}
	if req.PrivateEgress != nil {
		out.PrivateEgress = new(cur.PrivateEgress)
	}
	if req.PlatformAPIEgress != nil {
		out.PlatformAPIEgress = new(cur.PlatformAPIEgress)
	}
	if req.Stopped != nil {
		out.Stopped = new(cur.Stopped)
	}
	if req.Scale != nil {
		out.Scale = inverseScale(cur.Scale)
	}
	if req.Sleep != nil {
		out.Sleep = inverseSleep(cur.Sleep)
	}
	if req.Placement != nil {
		out.Placement = &PatchPlacementRequest{Clear: cur.Placement == nil}
		if cur.Placement != nil {
			out.Placement.Labels, out.Placement.Nodes = maps.Clone(cur.Placement.Labels), slices.Clone(cur.Placement.Nodes)
		}
	}
	if req.Volumes != nil {
		vols := make([]VolumePatch, 0, len(cur.Volumes))
		for _, v := range cur.Volumes {
			bk := VolumeBackupPatchFrom(v.Backup)
			if bk == nil {
				bk = &VolumeBackupPatch{}
			}
			vols = append(vols, VolumePatch{Name: v.Name, MountPath: v.MountPath, SizeGi: v.SizeGi, StorageClass: v.StorageClass, AccessMode: v.AccessMode, Backup: bk})
		}
		out.Volumes = &vols
	}
	if req.Resources != nil {
		res := maps.Clone(cur.Resources)
		if res == nil {
			res = map[string]any{}
		}
		out.Resources = &res
	}
	if req.Repo != nil {
		out.Repo = &PatchRepoRequest{}
		if cur.Repo != nil {
			out.Repo = &PatchRepoRequest{URL: kube.StripRepoURLCredentials(cur.Repo.URL), Branch: cur.Repo.DefaultBranch, Path: cur.Repo.Path, Provider: cur.Repo.Provider}
		}
		if cur.Github != nil {
			out.Repo.InstallationID = cur.Github.InstallationID
		}
	}
	if req.PrivateSubmodules != nil || req.Repo != nil && cur.Repo != nil && len(cur.Repo.PrivateSubmodules) > 0 {
		list := []string{}
		if cur.Repo != nil {
			list = append(list, cur.Repo.PrivateSubmodules...)
		}
		out.PrivateSubmodules = &list
	}
	if req.Previews != nil {
		out.Previews = &PatchPreviewsRequest{Clear: cur.Previews == nil}
		if p := cur.Previews; p != nil {
			out.Previews.Disabled = p.Disabled
			if req.Previews.Clear || req.Previews.Seed != nil {
				out.Previews.Seed = new(p.Seed)
			}
		}
	}
	if req.DependencyUpdates != nil {
		out.DependencyUpdates = &DependencyUpdatesPatch{Clear: true}
		if d := cur.DependencyUpdates; d != nil {
			out.DependencyUpdates.Enabled = d.Enabled
			out.DependencyUpdates.Automerge = new(d.Automerge)
		}
	}
	if req.Static != nil {
		out.Static = &ServiceStaticSpec{}
		if s := cur.Static; s != nil {
			out.Static = &ServiceStaticSpec{BuilderImage: s.BuilderImage, RuntimeImage: s.RuntimeImage, BuildCmd: s.BuildCmd, OutputDir: s.OutputDir}
		}
	}
	if req.Buildpacks != nil {
		out.Buildpacks = &ServiceBuildpacksSpec{}
		if b := cur.Buildpacks; b != nil {
			out.Buildpacks = &ServiceBuildpacksSpec{BuilderImage: b.BuilderImage, LifecycleImage: b.LifecycleImage}
		}
	}
	if req.Image != nil || req.Runtime != nil && cur.Image != nil {
		out.Image = &ServiceImageSpec{PullSecret: new("")}
		if i := cur.Image; i != nil {
			out.Image = &ServiceImageSpec{Repository: i.Repository, Tag: i.Tag, PullSecret: new(i.PullSecret)}
		}
	}
	if req.Dockerfile != nil {
		out.Dockerfile = new(cur.Dockerfile)
	}
	if req.WatchPaths != nil {
		out.WatchPaths = new(append([]string{}, cur.WatchPaths...))
	}
	if req.Command != nil {
		out.Command = new(append([]string{}, cur.Command...))
	}
	if req.Release != nil {
		out.Release = &PatchReleaseRequest{Clear: true}
		if r := cur.Release; r != nil && len(r.Command) > 0 {
			out.Release = &PatchReleaseRequest{Command: slices.Clone(r.Command), TimeoutSeconds: r.TimeoutSeconds, Rehearse: new(r.Rehearse)}
		}
	}
	if req.SnapshotBeforeDeploy != nil {
		out.SnapshotBeforeDeploy = new(cur.SnapshotBeforeDeploy)
	}
	if req.WaitForCI != nil {
		out.WaitForCI = new(cur.WaitForCI)
	}
	if req.StrictBuildSecrets != nil {
		out.StrictBuildSecrets = new(cur.StrictBuildSecrets)
	}
	if req.AutoDeployPaused != nil {
		out.AutoDeployPaused = new(cur.AutoDeployPaused)
	}
	if req.RequestLimits != nil {
		var l kube.KusoRequestLimits
		if cur.RequestLimits != nil {
			l = *cur.RequestLimits
		}
		out.RequestLimits = &PatchRequestLimits{MaxConcurrent: new(l.MaxConcurrent), RatePerSecond: new(l.RatePerSecond), Burst: new(l.Burst)}
	}
	if req.Uptime != nil {
		var u kube.KusoServiceUptime
		if cur.Uptime != nil {
			u = *cur.Uptime
		}
		out.Uptime = &UpdateUptimeSpec{Disabled: new(u.Disabled), Path: new(u.Path)}
	}
	if req.Verify != nil {
		var v kube.KusoServiceVerify
		if cur.Verify != nil {
			v = *cur.Verify
		}
		checks := verifyCheckRequests(v.Checks)
		out.Verify = &UpdateVerifySpec{Window: new(v.Window), Guard: new(v.Guard), Checks: &checks}
	}
	if req.BuildArgs != nil {
		if len(cur.BuildArgs) > 0 {
			return PatchServiceRequest{}, false
		}
		out.BuildArgs = &map[string]string{}
	}
	if req.Files != nil {
		// File contents can be credentials; only "there were none" is stored.
		if len(cur.Files) > 0 {
			return PatchServiceRequest{}, false
		}
		out.Files = &[]kube.KusoFile{}
	}
	if req.PublicEnv != nil {
		out.PublicEnv = new(append([]string{}, cur.PublicEnv...))
	}
	if req.SecurityContext != nil {
		out.SecurityContext = &kube.KusoSecurityContext{}
		if cur.SecurityContext != nil {
			out.SecurityContext = new(*cur.SecurityContext)
		}
	}
	if req.Healthcheck != nil {
		out.Healthcheck = &kube.KusoHealthcheck{}
		if cur.Healthcheck != nil {
			out.Healthcheck = new(*cur.Healthcheck)
		}
	}
	if req.StopGraceSeconds != nil {
		out.StopGraceSeconds = new(cur.StopGraceSeconds)
	}
	if req.TCPLiveness != nil {
		out.TCPLiveness = new(cur.TCPLiveness)
	}
	return out, true
}

// revisionPatch is a patch as a revision stores it: with the preview seed
// command, which the API's PATCH body has no field for. Like the other
// commands it is redacted for readers without secrets:read.
type revisionPatch struct {
	PatchServiceRequest
	PreviewSeed *string `json:"previewSeed,omitempty"`
}

func newRevisionPatch(req PatchServiceRequest) revisionPatch {
	out := revisionPatch{PatchServiceRequest: req}
	if req.Previews != nil {
		out.PreviewSeed = req.Previews.Seed
	}
	return out
}

func decodeRevisionPatch(raw []byte) (PatchServiceRequest, error) {
	var p revisionPatch
	if err := json.Unmarshal(raw, &p); err != nil {
		return PatchServiceRequest{}, err
	}
	if p.PreviewSeed != nil && p.Previews != nil {
		p.Previews.Seed = p.PreviewSeed
	}
	return p.PatchServiceRequest, nil
}

func inverseScale(cur *kube.KusoScaleSpec) *PatchScaleRequest {
	if cur == nil {
		cur = &kube.KusoScaleSpec{Max: 5, TargetCPU: 70}
	}
	window := func(v *int) *int {
		if v == nil {
			return new(-1)
		}
		return new(*v)
	}
	return &PatchScaleRequest{
		Min: new(cur.MinValue()), Max: new(cur.Max), TargetCPU: new(cur.TargetCPU),
		ScaleUpStabilizationSeconds:   window(cur.ScaleUpStabilizationSeconds),
		ScaleDownStabilizationSeconds: window(cur.ScaleDownStabilizationSeconds),
		ScaleUpPods:                   new(cur.ScaleUpPods),
		ScaleUpPercent:                new(cur.ScaleUpPercent),
	}
}

func inverseSleep(cur *kube.KusoServiceSleep) *PatchSleepRequest {
	if cur == nil {
		cur = &kube.KusoServiceSleep{AfterMinutes: 30}
	}
	out := &PatchSleepRequest{
		Enabled: new(cur.Enabled), AfterMinutes: new(cur.AfterMinutes),
		NonProduction: new(cur.NonProduction), ServeStale: new(cur.ServeStale),
		WakeOn: &PatchWakeOnRequest{Clear: true},
	}
	if cur.WakeOn != nil && len(cur.WakeOn.ExcludePaths) > 0 {
		out.WakeOn = &PatchWakeOnRequest{ExcludePaths: slices.Clone(cur.WakeOn.ExcludePaths)}
	}
	return out
}

// UndoSnapshot is the snapshot whose replay takes a service revision's
// change back. ok is false for one that stored no earlier value.
func UndoSnapshot(raw []byte) (snapshot []byte, ok bool) {
	var snap struct {
		Op     string          `json:"op"`
		Before json.RawMessage `json:"before"`
	}
	if json.Unmarshal(raw, &snap) != nil || len(snap.Before) == 0 || string(snap.Before) == "null" {
		return nil, false
	}
	if snap.Op != "" {
		return snap.Before, true
	}
	return fmt.Appendf(nil, `{"patch":%s}`, snap.Before), true
}

// listBefore is nil for a list that was never set: replaying "unset" would
// store an empty one, which means something else.
func listBefore(list []string, snap func(*[]string) *revisionSnapshot) *revisionSnapshot {
	if list == nil {
		return nil
	}
	l := append([]string{}, list...)
	return snap(&l)
}

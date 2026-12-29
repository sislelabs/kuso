// Code generated from the server's Go types by server-go/internal/wiretypes. DO NOT EDIT.
// The field docs are on those types. Rewrite with `make update-goldens`.

package kusoApi

import apiv1 "github.com/sislelabs/kuso/api/apiv1"

type PatchServiceRequest struct {
	DisplayName          *string                       `json:"displayName,omitempty"`
	Port                 *int32                        `json:"port,omitempty"`
	Runtime              *string                       `json:"runtime,omitempty"`
	Domains              *[]apiv1.ServiceDomain        `json:"domains,omitempty"`
	Internal             *bool                         `json:"internal,omitempty"`
	PrivateEgress        *bool                         `json:"privateEgress,omitempty"`
	PlatformAPIEgress    *bool                         `json:"platformApiEgress,omitempty"`
	Stopped              *bool                         `json:"stopped,omitempty"`
	Scale                *PatchScaleRequest            `json:"scale,omitempty"`
	Sleep                *PatchSleepRequest            `json:"sleep,omitempty"`
	Placement            *PatchPlacementRequest        `json:"placement,omitempty"`
	Volumes              *[]VolumePatch                `json:"volumes,omitempty"`
	Resources            *map[string]any               `json:"resources,omitempty"`
	Repo                 *PatchRepoRequest             `json:"repo,omitempty"`
	PrivateSubmodules    *[]string                     `json:"privateSubmodules,omitempty"`
	Previews             *PatchServicePreviewsRequest  `json:"previews,omitempty"`
	DependencyUpdates    *apiv1.DependencyUpdatesPatch `json:"dependencyUpdates,omitempty"`
	Static               *apiv1.ServiceStatic          `json:"static,omitempty"`
	Buildpacks           *apiv1.ServiceBuildpacks      `json:"buildpacks,omitempty"`
	Image                *PatchImageRequest            `json:"image,omitempty"`
	Dockerfile           *string                       `json:"dockerfile,omitempty"`
	WatchPaths           *[]string                     `json:"watchPaths,omitempty"`
	Command              *[]string                     `json:"command,omitempty"`
	Release              *PatchReleaseRequest          `json:"release,omitempty"`
	SnapshotBeforeDeploy *bool                         `json:"snapshotBeforeDeploy,omitempty"`
	WaitForCI            *bool                         `json:"waitForCI,omitempty"`
	StrictBuildSecrets   *bool                         `json:"strictBuildSecrets,omitempty"`
	AutoDeployPaused     *bool                         `json:"autoDeployPaused,omitempty"`
	RequestLimits        *apiv1.RequestLimitsPatch     `json:"requestLimits,omitempty"`
	Uptime               *apiv1.UptimePatch            `json:"uptime,omitempty"`
	Verify               *VerifyPatch                  `json:"verify,omitempty"`
	BuildArgs            *map[string]string            `json:"buildArgs,omitempty"`
	PublicEnv            *[]string                     `json:"publicEnv,omitempty"`
	SecurityContext      *PatchSecurityContextRequest  `json:"securityContext,omitempty"`
	Files                *[]KusoFile                   `json:"files,omitempty"`
	Healthcheck          *Healthcheck                  `json:"healthcheck,omitempty"`
	StopGraceSeconds     *int                          `json:"stopGraceSeconds,omitempty"`
	TCPLiveness          *bool                         `json:"tcpLiveness,omitempty"`
}

type CreateEnvRequest struct {
	Name         string   `json:"name"`
	Branch       string   `json:"branch"`
	HostOverride string   `json:"host,omitempty"`
	ShareAddons  bool     `json:"shareAddons,omitempty"`
	SeedFrom     string   `json:"seedFrom,omitempty"`
	Addons       []string `json:"addons,omitempty"`
	S3ReadWrite  bool     `json:"s3ReadWrite,omitempty"`
}

type CreateCronRequest struct {
	Name                    string   `json:"name"`
	Schedule                string   `json:"schedule"`
	Command                 []string `json:"command"`
	Suspend                 bool     `json:"suspend,omitempty"`
	PinImage                bool     `json:"pinImage,omitempty"`
	ConcurrencyPolicy       string   `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   int      `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds int      `json:"startingDeadlineSeconds,omitempty"`
}

type UpdateCronRequest struct {
	DisplayName             *string  `json:"displayName,omitempty"`
	Schedule                *string  `json:"schedule,omitempty"`
	Command                 []string `json:"command,omitempty"`
	Suspend                 *bool    `json:"suspend,omitempty"`
	PinImage                *bool    `json:"pinImage,omitempty"`
	ConcurrencyPolicy       *string  `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   *int     `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds *int     `json:"startingDeadlineSeconds,omitempty"`
}

type CreateProjectCronRequest struct {
	Name                    string         `json:"name"`
	DisplayName             string         `json:"displayName,omitempty"`
	Kind                    string         `json:"kind"`
	Schedule                string         `json:"schedule"`
	URL                     string         `json:"url,omitempty"`
	Image                   *CronImage     `json:"image,omitempty"`
	Command                 []string       `json:"command,omitempty"`
	Suspend                 bool           `json:"suspend,omitempty"`
	PinImage                bool           `json:"pinImage,omitempty"`
	ConcurrencyPolicy       string         `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   int            `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds int            `json:"startingDeadlineSeconds,omitempty"`
	OnFailure               *CronOnFailure `json:"onFailure,omitempty"`
}

type UpdateProjectCronRequest struct {
	DisplayName             *string              `json:"displayName,omitempty"`
	Schedule                *string              `json:"schedule,omitempty"`
	Suspend                 *bool                `json:"suspend,omitempty"`
	PinImage                *bool                `json:"pinImage,omitempty"`
	URL                     *string              `json:"url,omitempty"`
	Image                   *CronImage           `json:"image,omitempty"`
	Command                 []string             `json:"command,omitempty"`
	ConcurrencyPolicy       *string              `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   *int                 `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds *int                 `json:"startingDeadlineSeconds,omitempty"`
	OnFailure               *CronOnFailureUpdate `json:"onFailure,omitempty"`
}

type PatchScaleRequest struct {
	Min                           *int `json:"min,omitempty"`
	Max                           *int `json:"max,omitempty"`
	TargetCPU                     *int `json:"targetCPU,omitempty"`
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   *int `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                *int `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

type PatchSleepRequest struct {
	Enabled       *bool               `json:"enabled,omitempty"`
	AfterMinutes  *int                `json:"afterMinutes,omitempty"`
	WakeOn        *PatchWakeOnRequest `json:"wakeOn,omitempty"`
	NonProduction *string             `json:"nonProduction,omitempty"`
	ServeStale    *bool               `json:"serveStale,omitempty"`
}

type PatchPlacementRequest struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
	Clear  bool              `json:"clear,omitempty"`
}

type VolumePatch struct {
	Name         string                `json:"name"`
	MountPath    string                `json:"mountPath"`
	SizeGi       int                   `json:"sizeGi,omitempty"`
	StorageClass string                `json:"storageClass,omitempty"`
	AccessMode   string                `json:"accessMode,omitempty"`
	Backup       *VolumeBackupSettings `json:"backup,omitempty"`
}

type PatchRepoRequest struct {
	URL            string `json:"url,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Path           string `json:"path,omitempty"`
	InstallationID int64  `json:"installationId,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Token          string `json:"token,omitempty"`
}

type PatchServicePreviewsRequest struct {
	Disabled bool `json:"disabled"`
	Clear    bool `json:"clear,omitempty"`
}

type PatchImageRequest struct {
	Repository string  `json:"repository,omitempty"`
	Tag        string  `json:"tag,omitempty"`
	PullSecret *string `json:"pullSecret,omitempty"`
}

type PatchReleaseRequest struct {
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	Clear          bool     `json:"clear,omitempty"`
	Rehearse       *bool    `json:"rehearse,omitempty"`
}

type VerifyPatch struct {
	Window *string        `json:"window,omitempty"`
	Guard  *bool          `json:"guard,omitempty"`
	Checks *[]VerifyCheck `json:"checks,omitempty"`
}

type PatchSecurityContextRequest struct {
	Capabilities             *PatchCapabilitiesRequest `json:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool                     `json:"allowPrivilegeEscalation,omitempty"`
	HostUsers                *bool                     `json:"hostUsers,omitempty"`
}

type KusoFile struct {
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

type Healthcheck struct {
	Path                     string `json:"path,omitempty"`
	Port                     int32  `json:"port,omitempty"`
	InitialDelaySeconds      int32  `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds            int32  `json:"periodSeconds,omitempty"`
	TimeoutSeconds           int32  `json:"timeoutSeconds,omitempty"`
	FailureThreshold         int32  `json:"failureThreshold,omitempty"`
	LivenessPath             string `json:"livenessPath,omitempty"`
	LivenessFailureThreshold int32  `json:"livenessFailureThreshold,omitempty"`
}

type CronImage struct {
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	PullPolicy string `json:"pullPolicy,omitempty"`
	PullSecret string `json:"pullSecret,omitempty"`
}

type CronOnFailure struct {
	WebhookURL string            `json:"webhookURL,omitempty"`
	SecretRef  *CronSecretKeyRef `json:"secretRef,omitempty"`
}

type CronOnFailureUpdate struct {
	WebhookURL string            `json:"webhookURL,omitempty"`
	SecretRef  *CronSecretKeyRef `json:"secretRef,omitempty"`
	Clear      bool              `json:"clear,omitempty"`
}

type PatchWakeOnRequest struct {
	ExcludePaths []string `json:"excludePaths,omitempty"`
	Clear        bool     `json:"clear,omitempty"`
}

type VolumeBackupSettings struct {
	Enabled       bool   `json:"enabled"`
	Schedule      string `json:"schedule,omitempty"`
	RetentionDays *int   `json:"retentionDays,omitempty"`
	StopDuring    bool   `json:"stopDuring,omitempty"`
}

type VerifyCheck struct {
	Path           string `json:"path"`
	Status         int    `json:"status,omitempty"`
	Contains       string `json:"contains,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

type PatchCapabilitiesRequest struct {
	Add []string `json:"add,omitempty"`
}

type CronSecretKeyRef struct {
	Name string `json:"name,omitempty"`
	Key  string `json:"key,omitempty"`
}

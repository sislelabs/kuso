package handlers

import (
	"reflect"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
)

// OpenAPIRequests is the request bodies only this package can name, for the
// OpenAPI document.
func OpenAPIRequests() map[string]reflect.Type {
	const p, s, a = "/api/projects/{project}", "/api/projects/{project}/services/{service}", "/api/projects/{project}/addons/{addon}"
	return map[string]reflect.Type{
		"POST /api/auth/login":                            reflect.TypeFor[loginRequest](),
		"POST /api/tokens/my":                             reflect.TypeFor[createTokenRequest](),
		"POST /api/invites":                               reflect.TypeFor[createInviteRequest](),
		"POST /api/users":                                 reflect.TypeFor[createUserRequest](),
		"PUT /api/users/{userId}/instance-role":           reflect.TypeFor[setInstanceRoleBody](),
		"PUT /api/groups/{id}/instance-role":              reflect.TypeFor[setInstanceRoleBody](),
		"POST /api/alerts":                                reflect.TypeFor[createAlertBody](),
		"POST /api/notifications":                         reflect.TypeFor[notifBody](),
		"PUT /api/instance-secrets":                       reflect.TypeFor[setInstanceSecretBody](),
		"POST " + p + "/grants":                           reflect.TypeFor[addGrantBody](),
		"PUT " + p + "/shared-secrets":                    reflect.TypeFor[setSharedSecretBody](),
		"POST " + p + "/registry-credentials":             reflect.TypeFor[registryLoginBody](),
		"POST " + s + "/env":                              reflect.TypeFor[apiv1.SetEnvRequest](),
		"POST " + s + "/secrets":                          reflect.TypeFor[setSecretRequest](),
		"POST " + s + "/restart":                          reflect.TypeFor[restartRequest](),
		"POST " + s + "/builds/{build}/rollback":          reflect.TypeFor[rollbackRequest](),
		"PUT " + s + "/envs/{env}/ip-allowlist":           reflect.TypeFor[projects.SetEnvIPAllowListRequest](),
		"PUT " + a + "/placement":                         reflect.TypeFor[kube.KusoPlacement](),
		"POST " + a + "/public-tcp":                       reflect.TypeFor[addons.PublicTCPOptions](),
		"POST " + a + "/reattach":                         reflect.TypeFor[ReattachAddonRequest](),
		"POST " + a + "/sql/query":                        reflect.TypeFor[SQLQueryRequest](),
		"POST " + a + "/sql/rows":                         reflect.TypeFor[writeRowRequest](),
		"PATCH " + a + "/sql/rows":                        reflect.TypeFor[writeRowRequest](),
		"DELETE " + a + "/sql/rows":                       reflect.TypeFor[writeRowRequest](),
		"POST " + a + "/backups/restore":                  reflect.TypeFor[RestoreRequest](),
		"PUT " + a + "/pitr":                              reflect.TypeFor[SetPITRRequest](),
		"POST " + a + "/pitr/restore":                     reflect.TypeFor[PITRRestoreRequest](),
		"POST " + s + "/volumes/{volume}/backups/restore": reflect.TypeFor[RestoreVolumeRequest](),
	}
}

// OpenAPIResponses is the success answer of the reads a client decodes most.
func OpenAPIResponses() map[string]reflect.Type {
	const p, s = "/api/projects/{project}", "/api/projects/{project}/services/{service}"
	return map[string]reflect.Type{
		"GET /api/projects":                       reflect.TypeFor[[]kube.KusoProject](),
		"GET " + p:                                reflect.TypeFor[projects.DescribeResponse](),
		"GET " + p + "/services":                  reflect.TypeFor[[]kube.KusoService](),
		"GET " + s:                                reflect.TypeFor[kube.KusoService](),
		"GET " + p + "/envs":                      reflect.TypeFor[[]kube.KusoEnvironment](),
		"GET " + p + "/envs/{env}":                reflect.TypeFor[kube.KusoEnvironment](),
		"GET " + p + "/addons":                    reflect.TypeFor[[]kube.KusoAddon](),
		"GET " + s + "/builds":                    reflect.TypeFor[[]buildSummary](),
		"POST " + s + "/builds":                   reflect.TypeFor[createBuildBody](),
		"GET " + s + "/drift":                     reflect.TypeFor[projects.DriftReport](),
		"GET " + s + "/envs/{env}/access":         reflect.TypeFor[projects.EnvAccess](),
		"GET " + s + "/envs/{env}/resolved":       reflect.TypeFor[projects.ResolvedEnv](),
		"GET " + p + "/sandboxes":                 reflect.TypeFor[[]runs.Sandbox](),
		"POST " + p + "/sandboxes":                reflect.TypeFor[runs.Sandbox](),
		"GET " + p + "/sandboxes/{sandbox}":       reflect.TypeFor[runs.Sandbox](),
		"POST " + p + "/sandboxes/{sandbox}/exec": reflect.TypeFor[SandboxExecResult](),
		"POST " + s + "/exec":                     reflect.TypeFor[ServiceExecResult](),
		"GET /api/users/{userId}/access":          reflect.TypeFor[userAccessResponse](),
		"POST /api/tokens/my":                     reflect.TypeFor[createTokenResponse](),
		"POST /api/tokens/self/renew":             reflect.TypeFor[createTokenResponse](),
		"POST /api/auth/session/renew":            reflect.TypeFor[renewSessionResponse](),
		"POST /api/invites":                       reflect.TypeFor[createInviteResponse](),
	}
}

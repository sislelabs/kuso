package addons

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/kube"
)

// The fields in this file decide where an addon's stored password is sent.
// Changing one is equivalent to reading the password (SEC-R2-2), so the
// handlers ask for the same right.

// validatePooler checks the client-settable pooler fields. host lands in
// pgbouncer.ini, where a space or newline is another setting.
func validatePooler(p kube.KusoAddonPooler) error {
	if p.Host != "" && net.ParseIP(p.Host) == nil && len(validation.IsDNS1123Subdomain(strings.ToLower(p.Host))) > 0 {
		return fmt.Errorf("%w: pooler.host must be a hostname or IP address", ErrInvalid)
	}
	if p.Port < 0 || p.Port > 65535 {
		return fmt.Errorf("%w: pooler.port must be between 1 and 65535", ErrInvalid)
	}
	if p.PoolSize < 0 {
		return fmt.Errorf("%w: pooler.poolSize must not be negative", ErrInvalid)
	}
	if p.Enabled && p.ExternalBackend && p.Host == "" {
		return fmt.Errorf("%w: pooler.host is required with pooler.externalBackend: the hostname of the external database", ErrInvalid)
	}
	return nil
}

// fillPoolerLogin adds the POSTGRES_USER and POSTGRES_PASSWORD an external
// addon's pooler signs in with, taken from DATABASE_URL when the Secret holds
// only that. The pooler pod mounts both keys and can't start without them.
func fillPoolerLogin(pooler *kube.KusoAddonPooler, data map[string][]byte) error {
	if pooler == nil || !pooler.Enabled || !pooler.ExternalBackend || len(data["POSTGRES_USER"]) > 0 && len(data["POSTGRES_PASSWORD"]) > 0 {
		return nil
	}
	if u, err := url.Parse(string(data["DATABASE_URL"])); err == nil && u.User != nil {
		if pw, _ := u.User.Password(); u.User.Username() != "" && pw != "" {
			data["POSTGRES_USER"], data["POSTGRES_PASSWORD"] = []byte(u.User.Username()), []byte(pw)
			return nil
		}
	}
	return fmt.Errorf("%w: the pooler needs a login: set POSTGRES_USER and POSTGRES_PASSWORD, or a DATABASE_URL that holds both", ErrInvalid)
}

// PoolerTarget is where the pooler sends the password it logs in with.
func PoolerTarget(p *kube.KusoAddonPooler) string {
	if p == nil {
		p = &kube.KusoAddonPooler{}
	}
	port := p.Port
	if port == 0 {
		port = 5432
	}
	return fmt.Sprintf("%t|%s|%d", p.ExternalBackend, strings.ToLower(p.Host), port)
}

func (p *AddonPoolerPatch) apply(cur *kube.KusoAddonPooler) {
	if p.Enabled != nil {
		cur.Enabled = *p.Enabled
	}
	if p.ExternalBackend != nil {
		cur.ExternalBackend = *p.ExternalBackend
	}
	if p.Host != nil {
		cur.Host = strings.TrimSpace(*p.Host)
	}
	if p.Port != nil {
		cur.Port = *p.Port
	}
	if p.PoolSize != nil {
		cur.PoolSize = *p.PoolSize
	}
}

// PoolerTargetChanged reports whether p points the pooler, and the password
// it logs in with, somewhere other than spec does.
func PoolerTargetChanged(spec kube.KusoAddonSpec, p *AddonPoolerPatch) bool {
	if p == nil {
		return false
	}
	next := kube.KusoAddonPooler{}
	if spec.Pooler != nil {
		next = *spec.Pooler
	}
	p.apply(&next)
	return PoolerTarget(&next) != PoolerTarget(spec.Pooler)
}

// AdoptsWithPoolerTarget reports whether req pairs an existing Secret, whose
// values its caller may not know, with a pooler host of the caller's choice.
func (req CreateAddonRequest) AdoptsWithPoolerTarget() bool {
	return req.External != nil && req.External.SecretName != "" && PoolerTarget(req.Pooler) != PoolerTarget(nil)
}

// RevertMoves reports what replaying an addon revision would move: the host
// the pooler's password goes to, and the bucket backups are written to.
func (s *Service) RevertMoves(ctx context.Context, project, name string, patch json.RawMessage) (pooler, bucket bool, err error) {
	var req UpdateAddonRequest
	if err := json.Unmarshal(patch, &req); err != nil {
		return false, false, fmt.Errorf("%w: decode addon revert patch: %v", ErrInvalid, err)
	}
	cur, err := s.GetOwned(ctx, project, name)
	if err != nil {
		return false, false, err
	}
	if req.Backup != nil && req.Backup.Bucket != nil {
		have := ""
		if cur.Spec.Backup != nil {
			have = cur.Spec.Backup.Bucket
		}
		bucket = strings.TrimSpace(*req.Backup.Bucket) != have
	}
	return PoolerTargetChanged(cur.Spec, req.Pooler), bucket, nil
}

var secretKeyRe = regexp.MustCompile(`(?i)(^|_)(PASSWORD|PASS|PASSWD|SECRET|TOKEN|KEY|KEY_ID|USER|USERNAME)$`)

// EndpointKeys returns the credentials that say where to connect rather than
// what to present there. Merged into the source Secret one at a time, such a
// key sends the password kept next to it to the new endpoint. A URL that
// carries its own password takes nothing stored along.
func EndpointKeys(credentials map[string]string) []string {
	var out []string
	for k, v := range credentials {
		if secretKeyRe.MatchString(k) {
			continue
		}
		if u, err := url.Parse(v); err == nil && u.Host != "" && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				continue
			}
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

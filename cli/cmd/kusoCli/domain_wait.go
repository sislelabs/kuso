package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/go-resty/resty/v2"
)

var (
	domainsAddWait        bool
	domainsAddWaitTimeout time.Duration
)

// waitDomainReady blocks until host is served with a valid certificate (or,
// for a host without TLS, until its DNS points at the cluster). A cause no
// wait fixes ends it at once with what to do.
func waitDomainReady(project, service, env, host string, tls bool, timeout time.Duration) error {
	if env == "" {
		env = "production"
	}
	path := servicePath(project, service, "envs/"+url.PathEscape(env)+"/domains/status") + "?fresh=1"
	last := "not listed yet"
	p := newPoller(10*time.Second, timeout, 12)
	err := p.run("poll domain status", func() (*resty.Response, error) {
		return api.RawGet(path)
	}, func(body []byte) (bool, error) {
		var out struct {
			Domains []domainStatus `json:"domains"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return false, fmt.Errorf("decode domain status: %w", err)
		}
		for _, d := range out.Domains {
			if d.Host != host {
				continue
			}
			label, detail := domainVerdict(d)
			last = label
			if detail != "" {
				last += ": " + detail
			}
			switch {
			case !tls:
				return d.DNS.Status == "ok" || d.DNS.Status == "proxied", nil
			case d.TLS.Status == "ready" || d.TLS.Status == "external":
				return true, nil
			case d.TLS.Cause == "cert_manager_missing" || d.TLS.Cause == "caa":
				return false, &rolloutError{state: "domain_blocked", msg: fmt.Sprintf("%s: %s", host, last)}
			}
			return false, nil
		}
		return false, nil
	})
	if errors.Is(err, errPollTimeout) {
		return &rolloutError{state: "timeout", msg: fmt.Sprintf("%s after %s: %s", host, timeout, last)}
	}
	if err == nil {
		fmt.Printf("%s is served (%s)\n", host, last)
	}
	return err
}

func init() {
	domainsAddCmd.Flags().BoolVar(&domainsAddWait, "wait", false, "block until the host is served with a valid certificate (DNS must point at the cluster)")
	domainsAddCmd.Flags().DurationVar(&domainsAddWaitTimeout, "wait-timeout", 15*time.Minute, "with --wait, how long to wait")
	addAddonWait(addonUpdateCmd)
}

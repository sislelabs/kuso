package kube

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// KusoFile is one file kuso mounts into a service's containers. Exactly one
// of Content and SecretKey is set.
type KusoFile struct {
	Path string `json:"path"`
	// Content is the file's text.
	Content string `json:"content,omitempty"`
	// SecretKey is a key of the service's own managed Secret. An environment
	// that has its own value for the key mounts that one.
	SecretKey string `json:"secretKey,omitempty"`
	// Mode is the octal permission, "0444" when empty.
	Mode string `json:"mode,omitempty"`
}

// KusoEnvFile is a KusoFile as one environment mounts it. The server writes
// Secret; it is never taken from a request.
type KusoEnvFile struct {
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	Secret    string `json:"secret,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	// Mode is the permission as a number; 0 is 0444.
	Mode int32 `json:"mode,omitempty"`
}

// EnvFiles resolves a service's files for one environment. A secret file
// comes from the environment's own Secret when that holds the key, else from
// the service's, and only from one the environment already mounts as
// variables, so a file never reaches a Secret the environment doesn't. A
// file whose key is in neither is left out.
func (c *Client) EnvFiles(ctx context.Context, ns, project, service, env string, files []KusoFile, mounted []string) ([]KusoEnvFile, error) {
	short := ServiceShort(project, service)
	if env == "" {
		env = "production"
	}
	from := []string{EnvScopeSecretName(project, short, env), ServiceSecretName(project, short)}
	return c.filesFrom(ctx, ns, ServiceSecretName(project, short), from, files, mounted)
}

// FilesOfEnv is EnvFiles for an env CR: the Secrets are the ones it lists as
// its own, the last of which wins.
func (c *Client) FilesOfEnv(ctx context.Context, ns, project, service string, env *KusoEnvironment, files []KusoFile) ([]KusoEnvFile, error) {
	if _, listed := env.Annotations[AnnManagedSecrets]; !listed {
		return c.EnvFiles(ctx, ns, project, service, env.Labels[LabelEnv], files, env.Spec.EnvFromSecrets)
	}
	env, err := c.WithOwnedSecrets(ctx, ns, project, env)
	if err != nil {
		return nil, err
	}
	from := EnvManagedSecrets(project, env)
	slices.Reverse(from)
	var unread string
	if len(from) > 0 {
		unread = from[0]
	}
	return c.filesFrom(ctx, ns, unread, from, files, env.Spec.EnvFromSecrets)
}

// filesFrom reads each secret file from the first of from that holds its
// key. Without a clientset every key counts as held by unread.
func (c *Client) filesFrom(ctx context.Context, ns, unread string, from []string, files []KusoFile, mounted []string) ([]KusoEnvFile, error) {
	if len(files) == 0 {
		return nil, nil
	}
	keys := map[string]map[string]bool{}
	has := func(secret, key string) (bool, error) {
		if c.Clientset == nil {
			return secret == unread, nil
		}
		held, read := keys[secret]
		if !read {
			held = map[string]bool{}
			sec, err := c.Clientset.CoreV1().Secrets(ns).Get(ctx, secret, metav1.GetOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("get secret %s: %w", secret, err)
			}
			if err == nil {
				for k := range sec.Data {
					held[k] = true
				}
				for k := range sec.StringData {
					held[k] = true
				}
			}
			keys[secret] = held
		}
		return held[key], nil
	}
	var out []KusoEnvFile
	for _, f := range files {
		e := KusoEnvFile{Path: f.Path, Content: f.Content}
		if m, err := strconv.ParseInt(f.Mode, 8, 32); err == nil {
			e.Mode = int32(m)
		}
		if f.SecretKey != "" {
			e.Content, e.SecretKey = "", f.SecretKey
			for _, name := range from {
				if !slices.Contains(mounted, name) {
					continue
				}
				ok, err := has(name, f.SecretKey)
				if err != nil {
					return nil, err
				}
				if ok {
					e.Secret = name
					break
				}
			}
			if e.Secret == "" {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

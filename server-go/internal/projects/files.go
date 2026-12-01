package projects

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

const (
	maxFiles            = 32
	maxFileContent      = 64 << 10
	maxFileContentTotal = 256 << 10
	// A secret file's value is an environment variable too, and Linux
	// refuses to start a process with one over 128 KiB.
	maxSecretFile = 100 << 10
)

var (
	filePathRE = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]+$`)
	fileModeRE = regexp.MustCompile(`^0[0-7]{3}$`)

	// systemDirs are where a mounted file could replace what the container
	// itself is made of, or what the kubelet puts there.
	systemDirs = []string{
		"/proc", "/sys", "/dev", "/boot",
		"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
		"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/lib32", "/usr/lib64", "/usr/local/bin", "/usr/local/sbin", "/usr/local/lib",
		"/etc/pam.d", "/etc/security", "/etc/sudoers.d", "/etc/ld.so.conf.d", "/etc/profile.d", "/etc/cron.d",
		"/run/secrets/kubernetes.io", "/var/run/secrets/kubernetes.io",
	}
	systemFiles = []string{
		"/etc/passwd", "/etc/shadow", "/etc/group", "/etc/gshadow", "/etc/sudoers", "/etc/profile", "/etc/crontab",
		"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/mtab", "/etc/ld.so.preload", "/etc/ld.so.cache", "/etc/ld.so.conf",
		"/etc/nsswitch.conf", "/etc/environment", "/.dockerenv", "/init",
		"/etc", "/usr", "/usr/local", "/var", "/run", "/home", "/root", "/tmp", "/opt", "/srv", "/mnt", "/media", "/run/secrets", "/var/run", "/var/run/secrets",
	}
)

// under reports whether p is dir or inside it.
func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func validateFilePath(p string) error {
	switch {
	case len(p) > 255 || !filePathRE.MatchString(p):
		return fmt.Errorf("%w: file path %q must be absolute and made of letters, digits and ._@+-/ (255 characters at most)", ErrInvalid, p)
	case path.Clean(p) != p:
		return fmt.Errorf("%w: file path %q must be the plain path, with no .., // or trailing slash", ErrInvalid, p)

	case slices.Contains(systemFiles, p) || slices.ContainsFunc(systemDirs, func(d string) bool { return under(p, d) }):
		return fmt.Errorf("%w: %s belongs to the system and can't be replaced", ErrInvalid, p)
	}
	return nil
}

// NormalizeFiles validates a service's whole file list.
func NormalizeFiles(in []kube.KusoFile) ([]kube.KusoFile, error) {
	if len(in) > maxFiles {
		return nil, fmt.Errorf("%w: %d files; a service can have %d", ErrInvalid, len(in), maxFiles)
	}
	out := make([]kube.KusoFile, 0, len(in))
	total := 0
	for _, f := range in {
		f.Path, f.SecretKey, f.Mode = strings.TrimSpace(f.Path), strings.TrimSpace(f.SecretKey), strings.TrimSpace(f.Mode)
		if err := validateFilePath(f.Path); err != nil {
			return nil, err
		}
		switch {
		case f.SecretKey != "" && f.Content != "":
			return nil, fmt.Errorf("%w: file %s sets both content and secretKey", ErrInvalid, f.Path)
		case f.SecretKey != "" && !envNameValid(f.SecretKey):
			return nil, fmt.Errorf("%w: file %s: secretKey %q must be a name like TLS_KEY, set with `kuso secret set`", ErrInvalid, f.Path, f.SecretKey)
		case f.Mode != "" && !fileModeRE.MatchString(f.Mode):
			return nil, fmt.Errorf("%w: file %s: mode must be octal like 0444 or 0755", ErrInvalid, f.Path)
		case len(f.Content) > maxFileContent:
			return nil, fmt.Errorf("%w: file %s is %d KiB; the limit is %d KiB", ErrInvalid, f.Path, len(f.Content)>>10, maxFileContent>>10)
		case !utf8.ValidString(f.Content) || strings.ContainsRune(f.Content, 0):
			return nil, fmt.Errorf("%w: file %s is not text", ErrInvalid, f.Path)
		}
		total += len(f.Content)
		for _, o := range out {
			if under(f.Path, o.Path) || under(o.Path, f.Path) {
				return nil, fmt.Errorf("%w: files %s and %s overlap", ErrInvalid, o.Path, f.Path)
			}
		}
		out = append(out, f)
	}
	if total > maxFileContentTotal {
		return nil, fmt.Errorf("%w: the files hold %d KiB together; the limit is %d KiB", ErrInvalid, total>>10, maxFileContentTotal>>10)
	}
	slices.SortFunc(out, func(a, b kube.KusoFile) int { return strings.Compare(a.Path, b.Path) })
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// checkFilesAndVolumes refuses a file on, inside or around a volume's mount:
// kubelet would create a placeholder for it in the volume.
func checkFilesAndVolumes(files []kube.KusoFile, vols []kube.KusoVolume) error {
	for _, f := range files {
		for _, v := range vols {
			if under(f.Path, path.Clean(v.MountPath)) || under(path.Clean(v.MountPath), f.Path) {
				return fmt.Errorf("%w: file %s overlaps volume %s (%s)", ErrInvalid, f.Path, v.Name, v.MountPath)
			}
		}
	}
	return nil
}

// unmaskFiles puts the stored content back where the caller echoed the mask.
func unmaskFiles(in, stored []kube.KusoFile) ([]kube.KusoFile, error) {
	out := slices.Clone(in)
	for i := range out {
		if out[i].Content != EnvMaskSentinel {
			continue
		}
		j := slices.IndexFunc(stored, func(f kube.KusoFile) bool { return f.Path == out[i].Path && f.SecretKey == "" })
		if j < 0 {
			return nil, fmt.Errorf("%w: file %s: content is the masked placeholder and nothing is stored to keep", ErrInvalid, out[i].Path)
		}
		out[i].Content = stored[j].Content
	}
	return out, nil
}

// MaskFiles blanks the contents of a file list.
func MaskFiles(files []kube.KusoFile) {
	for i := range files {
		if files[i].Content != "" {
			files[i].Content = EnvMaskSentinel
		}
	}
}

// MaskEnvFiles is MaskFiles for an environment's copy.
func MaskEnvFiles(files []kube.KusoEnvFile) {
	for i := range files {
		if files[i].Content != "" {
			files[i].Content = EnvMaskSentinel
		}
	}
}

// envFiles resolves files for env as it stands.
func (s *Service) envFiles(ctx context.Context, ns, project, service string, files []kube.KusoFile, env *kube.KusoEnvironment) ([]kube.KusoEnvFile, error) {
	return s.Kube.EnvFiles(ctx, ns, project, service, env.Labels[labelEnv], files, env.Spec.EnvFromSecrets)
}

// ServiceFile is one file of a service and where it is mounted.
type ServiceFile struct {
	kube.KusoFile
	// Missing are the environments that don't mount the file, because its
	// secretKey isn't set there.
	Missing []string `json:"missing,omitempty"`
}

// ListFiles returns the service's files.
func (s *Service) ListFiles(ctx context.Context, project, service string) ([]ServiceFile, error) {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project, labelService: kube.ServiceShort(project, service)})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	out := make([]ServiceFile, 0, len(svc.Spec.Files))
	for _, f := range svc.Spec.Files {
		sf := ServiceFile{KusoFile: f}
		for i := range envs {
			if envs[i].Spec.Service != svc.Name {
				continue
			}
			if !slices.ContainsFunc(envs[i].Spec.Files, func(e kube.KusoEnvFile) bool { return e.Path == f.Path }) {
				sf.Missing = append(sf.Missing, envGroupOf(&envs[i]))
			}
		}
		slices.Sort(sf.Missing)
		out = append(out, sf)
	}
	return out, nil
}

// SetFile adds or replaces one file.
func (s *Service) SetFile(ctx context.Context, project, service string, f kube.KusoFile) error {
	if f.SecretKey != "" {
		if err := s.checkSecretFileSize(ctx, project, service, f); err != nil {
			return err
		}
	}
	return s.editFiles(ctx, project, service, func(cur []kube.KusoFile) ([]kube.KusoFile, error) {
		next := slices.DeleteFunc(slices.Clone(cur), func(o kube.KusoFile) bool { return o.Path == strings.TrimSpace(f.Path) })
		return append(next, f), nil
	})
}

// DeleteFile unmounts one file.
func (s *Service) DeleteFile(ctx context.Context, project, service, filePath string) error {
	return s.editFiles(ctx, project, service, func(cur []kube.KusoFile) ([]kube.KusoFile, error) {
		next := slices.DeleteFunc(slices.Clone(cur), func(o kube.KusoFile) bool { return o.Path == filePath })
		if len(next) == len(cur) {
			return nil, fmt.Errorf("%w: file %s", ErrNotFound, filePath)
		}
		return next, nil
	})
}

func (s *Service) editFiles(ctx context.Context, project, service string, edit func([]kube.KusoFile) ([]kube.KusoFile, error)) error {
	cur, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	next, err := edit(cur.Spec.Files)
	if err != nil {
		return err
	}
	if next == nil {
		next = []kube.KusoFile{}
	}
	_, err = s.PatchService(withExpectedFiles(ctx, cur.Spec.Files), project, service, PatchServiceRequest{Files: &next})
	return err
}

type expectedFilesKey struct{}

// withExpectedFiles makes PatchService refuse the write when the stored
// files are no longer these.
func withExpectedFiles(ctx context.Context, files []kube.KusoFile) context.Context {
	return context.WithValue(ctx, expectedFilesKey{}, files)
}

func checkExpectedFiles(ctx context.Context, stored []kube.KusoFile) error {
	want, ok := ctx.Value(expectedFilesKey{}).([]kube.KusoFile)
	if ok && !slices.Equal(want, stored) {
		return fmt.Errorf("%w: the service's files changed since they were read; try again", ErrConflict)
	}
	return nil
}

// checkSecretFileSize refuses a key whose value is too big to also be an
// environment variable of the same container.
func (s *Service) checkSecretFileSize(ctx context.Context, project, service string, f kube.KusoFile) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.ServiceSecretName(project, kube.ServiceShort(project, service)), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get managed secret: %w", err)
	}
	if n := len(secretValue(sec, f.SecretKey)); n > maxSecretFile {
		return fmt.Errorf("%w: secret %s is %d KiB; a secret file can be %d KiB", ErrInvalid, f.SecretKey, n>>10, maxSecretFile>>10)
	}
	return nil
}

func secretValue(sec *corev1.Secret, key string) []byte {
	if v, ok := sec.Data[key]; ok {
		return v
	}
	return []byte(sec.StringData[key])
}

// fileOfSecretKey is the path of the file that mounts key, "" for none.
func fileOfSecretKey(files []kube.KusoFile, key string) string {
	for _, f := range files {
		if f.SecretKey == key {
			return f.Path
		}
	}
	return ""
}

// CheckSecretKeyUnused refuses to remove a service-wide secret a file is
// mounted from: the file would vanish from running pods' next start.
func (s *Service) CheckSecretKeyUnused(ctx context.Context, project, service, key string) error {
	svc, err := s.GetService(ctx, project, service)
	if errors.Is(err, ErrNotFound) {
		return nil // the removal itself answers this
	}
	if err != nil {
		return err
	}
	if p := fileOfSecretKey(svc.Spec.Files, key); p != "" {
		return fmt.Errorf("%w: %s is mounted as %s; remove the file first", ErrConflict, key, p)
	}
	return nil
}

// ResyncSecretFiles re-resolves the files mounted from key after its value
// was set or removed in some scope.
func (s *Service) ResyncSecretFiles(ctx context.Context, project, service, key string) error {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	short := kube.ServiceShort(project, service)
	svc, err := s.getOwnedService(ctx, ns, project, short)
	if err != nil {
		return err
	}
	if fileOfSecretKey(svc.Spec.Files, key) == "" {
		return nil
	}
	return s.propagateChangedToEnvs(ctx, ns, project, short, svc, changedFields{Files: true})
}

// resyncAllSecretFiles is ResyncSecretFiles when which keys changed isn't
// known.
func (s *Service) resyncAllSecretFiles(ctx context.Context, ns, project, service string) error {
	svc, err := s.getOwnedService(ctx, ns, project, kube.ServiceShort(project, service))
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if !slices.ContainsFunc(svc.Spec.Files, func(f kube.KusoFile) bool { return f.SecretKey != "" }) {
		return nil
	}
	return s.propagateChangedToEnvs(ctx, ns, project, kube.ServiceShort(project, service), svc, changedFields{Files: true})
}

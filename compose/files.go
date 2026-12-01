package compose

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/types"
)

// File mirrors spec.FileSpec.
type File struct {
	Path      string `yaml:"path"`
	Content   string `yaml:"content,omitempty"`
	SecretKey string `yaml:"secretKey,omitempty"`
	Mode      string `yaml:"mode,omitempty"`
}

// Options tunes a conversion.
type Options struct {
	// ReadFile returns the text of a file the compose file names, by the
	// path it is written with. nil when there are no files to read (an
	// uploaded compose file). ErrNotAFile marks a directory.
	ReadFile func(name string) (string, error)
}

// ErrNotAFile is ReadFile's answer for a directory.
var ErrNotAFile = errors.New("not a regular file")

// The server's limits (server-go/internal/projects/files.go). A file over
// them would fail the whole apply, so it is flagged here instead.
const (
	maxFiles            = 32
	maxFileContent      = 64 << 10
	maxFileContentTotal = 256 << 10
)

var (
	filePathRE = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]+$`)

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

// FilePathAllowed mirrors the server's rule for a mounted file's path.
func FilePathAllowed(p string) bool {
	if len(p) > 255 || !filePathRE.MatchString(p) || path.Clean(p) != p {
		return false
	}
	for _, f := range systemFiles {
		if p == f {
			return false
		}
	}
	for _, d := range systemDirs {
		if p == d || strings.HasPrefix(p, d+"/") {
			return false
		}
	}
	return true
}

// secretFileRE matches file names whose contents are usually a credential:
// they must not land in a kuso.yaml someone commits.
var secretFileRE = regexp.MustCompile(`(?i)(\.(key|pem|p12|pfx|jks|keystore|kdbx|asc|gpg)$|^\.env|\.env$|secret|credential|passwd|password|token|id_(rsa|dsa|ecdsa|ed25519)|service[-_]?account|htpasswd)`)

var nonKey = regexp.MustCompile(`[^A-Z0-9_]+`)

// secretKeyName turns a compose secret or file name into a variable name.
func secretKeyName(name string) string {
	k := strings.Trim(nonKey.ReplaceAllString(strings.ToUpper(name), "_"), "_")
	if k == "" || k[0] >= '0' && k[0] <= '9' {
		k = "FILE_" + k
	}
	return k
}

type fileSet struct {
	svc   string
	rep   *Report
	opts  Options
	files []File
	total int
}

// add records one file, or says why kuso can't mount it.
func (s *fileSet) add(what string, f File) {
	switch {
	case !FilePathAllowed(f.Path):
		s.rep.flag(s.svc, "%s not imported: kuso can't mount a file at %q", what, f.Path)
		return
	case len(s.files) >= maxFiles:
		s.rep.flag(s.svc, "%s not imported: a kuso service can mount %d files", what, maxFiles)
		return
	case s.total+len(f.Content) > maxFileContentTotal:
		s.rep.flag(s.svc, "%s not imported: the service's files would hold more than %d KiB together", what, maxFileContentTotal>>10)
		return
	}
	for _, o := range s.files {
		if o.Path == f.Path || strings.HasPrefix(o.Path, f.Path+"/") || strings.HasPrefix(f.Path, o.Path+"/") {
			s.rep.flag(s.svc, "%s not imported: %s is already mounted", what, o.Path)
			return
		}
	}
	s.total += len(f.Content)
	s.files = append(s.files, f)
	if f.SecretKey != "" {
		s.rep.flag(s.svc, "%s → secret file %s. Its contents are NOT in kuso.yaml; set them after the import with `kuso secret set <project> <service> %s - < <file>`", what, f.Path, f.SecretKey)
		return
	}
	s.rep.service(s.svc, "%s → file %s (%d bytes)", what, f.Path, len(f.Content))
}

// text reads a referenced file.
func (s *fileSet) text(what, name string) (string, bool) {
	if s.opts.ReadFile == nil {
		s.rep.flag(s.svc, "%s not imported: its file %q is not in the upload. Run `kuso import compose` next to the compose file, or add it under `files:`", what, name)
		return "", false
	}
	text, err := s.opts.ReadFile(name)
	switch {
	case errors.Is(err, ErrNotAFile):
		s.rep.flag(s.svc, "%s not imported: %q is a directory; kuso mounts single files, so list them under `files:`, or use a volume", what, name)
	case err != nil:
		s.rep.flag(s.svc, "%s not imported: %q can't be read (%v)", what, name, err)
	case len(text) > maxFileContent:
		s.rep.flag(s.svc, "%s not imported: %q is over %d KiB; build it into the image", what, name, maxFileContent>>10)
	case !utf8.ValidString(text) || strings.ContainsRune(text, 0):
		s.rep.flag(s.svc, "%s not imported: %q is not text; build it into the image", what, name)
	default:
		return text, true
	}
	return "", false
}

func octal(mode *uint32) string {
	if mode == nil {
		return ""
	}
	if m := *mode & 0o777; m != 0o444 {
		return fmt.Sprintf("0%03o", m)
	}
	return ""
}

// convertFiles maps configs, secrets and single-file bind mounts.
func convertFiles(svc types.ServiceConfig, proj *types.Project, opts Options, rep *Report) []File {
	s := &fileSet{svc: svc.Name, rep: rep, opts: opts}
	for _, c := range svc.Configs {
		def := proj.Configs[c.Source]
		target := c.Target
		if target == "" {
			target = "/" + c.Source
		}
		what := fmt.Sprintf("config %q", c.Source)
		f := File{Path: target, Mode: octal((*uint32)(c.Mode))}
		switch {
		case def.Content != "":
			text, vars := interpolate(def.Content)
			if len(vars) > 0 {
				rep.flag(svc.Name, "%s references ${%s} with no default; it is imported as the literal text", what, strings.Join(vars, "}, ${"))
			}
			f.Content = text
		case def.File != "":
			if secretFileRE.MatchString(path.Base(def.File)) {
				f.SecretKey = secretKeyName(c.Source)
				break
			}
			text, ok := s.text(what, def.File)
			if !ok {
				continue
			}
			f.Content = text
		default:
			rep.flag(svc.Name, "%s not imported: it has no file or content here (external or from the environment); add it under `files:`", what)
			continue
		}
		s.add(what, f)
	}
	for _, c := range svc.Secrets {
		target := c.Target
		switch {
		case target == "":
			target = "/run/secrets/" + c.Source
		case !strings.HasPrefix(target, "/"):
			target = "/run/secrets/" + target
		}
		s.add(fmt.Sprintf("secret %q", c.Source), File{Path: target, SecretKey: secretKeyName(c.Source), Mode: octal((*uint32)(c.Mode))})
	}
	for _, v := range svc.Volumes {
		if v.Type != "bind" {
			continue
		}
		what := fmt.Sprintf("bind mount %q→%q", v.Source, v.Target)
		if opts.ReadFile == nil || strings.HasPrefix(v.Source, "/") || strings.HasPrefix(v.Source, "~") {
			rep.skip(svc.Name, "%s not imported — host paths don't exist on kuso nodes; use a named volume, or `files:` for a single file", what)
			continue
		}
		if secretFileRE.MatchString(path.Base(v.Source)) {
			s.add(what, File{Path: v.Target, SecretKey: secretKeyName(path.Base(v.Source))})
			continue
		}
		text, ok := s.text(what, v.Source)
		if !ok {
			continue
		}
		if !v.ReadOnly {
			rep.flag(svc.Name, "%s was writable; on kuso the file is read-only and the app can't change it", what)
		}
		s.add(what, File{Path: v.Target, Content: text})
	}
	sort.Slice(s.files, func(i, j int) bool { return s.files[i].Path < s.files[j].Path })
	return s.files
}

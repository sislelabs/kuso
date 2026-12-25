package kusoCli

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

const (
	// cpMaxBytes matches the server's cap on one exec.
	cpMaxBytes   = 1 << 30
	cpMaxEntries = 100_000
)

var cpFlags execTarget

var cpCmd = &cobra.Command{
	Use:   "cp <project> <service> <source> <destination>",
	Short: "Copy a file or directory to or from a service's running pod",
	Long: `Copies between this machine and a running pod. The side in the pod starts
with a colon and is an absolute path. A destination ending in / is a directory
to copy into; otherwise it names the copy.

It runs tar in the container (as 'kubectl cp' does), so the image needs tar,
and writes there as the container's user. Only regular files and directories
are copied: symbolic links and devices are skipped, and nothing is written
outside the destination. Up to 1 GiB per copy. Files written to a pod vanish
with it unless the path is on a volume.

Needs the admin role on the project and is audit-logged, like 'kuso shell'.`,
	Example: `  kuso cp shop web :/data/report.csv ./report.csv
  kuso cp shop web ./seed.sql :/tmp/seed.sql
  kuso cp shop web --env staging :/app/uploads ./backup/`,
	Args: cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		t := cpFlags
		t.project, t.service = args[0], args[1]
		src, dst := args[2], args[3]
		remoteSrc, remoteDst := strings.HasPrefix(src, ":"), strings.HasPrefix(dst, ":")
		var n int
		var err error
		switch {
		case remoteSrc == remoteDst:
			return errors.New("exactly one of source and destination must be in the pod (start it with a colon, like :/data/file)")
		case remoteSrc:
			n, err = cpDownload(t, src[1:], dst, cmd.ErrOrStderr())
		default:
			n, err = cpUpload(t, src, dst[1:], cmd.ErrOrStderr())
		}
		if err != nil {
			return fmt.Errorf("cp: %w", err)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "copied %d file(s)\n", n)
		return nil
	},
}

// cleanRemote checks a path in the pod and splits it.
func cleanRemote(p string) (dir, base string, err error) {
	if strings.ContainsAny(p, "\x00\n\r") {
		return "", "", errors.New("the path in the pod contains a control character")
	}
	if !path.IsAbs(p) {
		return "", "", fmt.Errorf("the path in the pod must be absolute, got %q", p)
	}
	p = path.Clean(p)
	if p == "/" {
		return "", "", errors.New("refusing to copy the whole root directory")
	}
	return path.Dir(p), path.Base(p), nil
}

func cpDownload(t execTarget, remote, local string, warn io.Writer) (int, error) {
	dir, base, err := cleanRemote(remote)
	if err != nil {
		return 0, err
	}
	localDir, name := filepath.Dir(local), filepath.Base(local)
	if st, err := os.Stat(local); err == nil && st.IsDir() || strings.HasSuffix(local, "/") || strings.HasSuffix(local, string(filepath.Separator)) {
		localDir, name = local, base
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(localDir)
	if err != nil {
		return 0, err
	}
	defer root.Close()

	pr, pw := io.Pipe()
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	var stderr bytes.Buffer
	go func() {
		// "./" so a name starting with "-" is never an option.
		code, err := runExec(t, []string{"tar", "cf", "-", "-C", dir, "./" + base}, nil, pw, &limitWriter{w: &stderr, left: 4 << 10})
		_ = pw.Close()
		done <- result{code, err}
	}()
	n, xerr := extractTar(pr, root, base, name, warn)
	if xerr != nil {
		// Stop the sender before waiting for it.
		_ = pr.CloseWithError(xerr)
	} else {
		_, _ = io.Copy(io.Discard, pr)
	}
	res := <-done
	switch {
	case res.err == nil && res.code != 0:
		return n, tarFailed(res.code, stderr.String())
	case xerr != nil:
		return n, xerr
	case res.err != nil:
		return n, res.err
	case n == 0:
		return 0, fmt.Errorf("%s has no regular files to copy", remote)
	}
	return n, nil
}

func cpUpload(t execTarget, local, remote string, warn io.Writer) (int, error) {
	into := strings.HasSuffix(remote, "/")
	local = filepath.Clean(local)
	st, err := os.Lstat(local)
	if err != nil {
		return 0, err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		if local, err = filepath.EvalSymlinks(local); err != nil {
			return 0, err
		}
	}
	var dir, base string
	if into && path.Clean(remote) == "/" {
		return 0, errors.New("refusing to write into the root directory")
	}
	if dir, base, err = cleanRemote(remote); err != nil {
		return 0, err
	}
	if into {
		dir, base = path.Join(dir, base), filepath.Base(local)
	}
	pr, pw := io.Pipe()
	count := make(chan int, 1)
	go func() {
		n, err := writeTar(pw, local, base, warn)
		count <- n
		_ = pw.CloseWithError(err)
	}()
	var stderr bytes.Buffer
	// Naming the archive's only top entry changes nothing tar writes, but
	// the server's audit row then shows the path, not just its folder.
	code, err := runExec(t, []string{"tar", "xf", "-", "-C", dir, "--", base}, pr, io.Discard, &limitWriter{w: &stderr, left: 4 << 10})
	_ = pr.CloseWithError(errors.New("copy stopped"))
	n := <-count
	if err != nil {
		return n, err
	}
	if code != 0 {
		return n, tarFailed(code, stderr.String())
	}
	if n == 0 {
		return 0, fmt.Errorf("%s has no regular files to copy", local)
	}
	return n, nil
}

func tarFailed(code int, stderr string) error {
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = "no output"
	}
	if code == 126 || code == 127 {
		msg += " (the image has no tar)"
	}
	return fmt.Errorf("tar in the container exited with %d: %s", code, msg)
}

// extractTar writes the archive's regular files and directories under root.
// base is the archive's top entry; it becomes name. The archive comes from
// the pod, so nothing in it is trusted: root keeps every write inside the
// destination, links and devices are dropped, and sizes are capped.
func extractTar(r io.Reader, root *os.Root, base, name string, warn io.Writer) (int, error) {
	files, entries, left := 0, 0, int64(cpMaxBytes)
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return files, fmt.Errorf("read archive: %w", err)
		}
		if entries++; entries > cpMaxEntries {
			return files, fmt.Errorf("more than %d files", cpMaxEntries)
		}
		rel, err := cpEntryPath(h.Name, base, name)
		if err != nil {
			return files, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, 0o755); err != nil {
				return files, err
			}
		case tar.TypeReg:
			if left -= h.Size; h.Size < 0 || left < 0 {
				return files, fmt.Errorf("more than %d MiB", cpMaxBytes>>20)
			}
			if err := writeRootFile(root, rel, tr, fs.FileMode(h.Mode)&0o777); err != nil {
				return files, err
			}
			files++
		default:
			fmt.Fprintf(warn, "skipped %q: not a regular file\n", rel)
		}
	}
}

// cpEntryPath maps an archive name onto the local destination.
func cpEntryPath(entry, base, name string) (string, error) {
	bad := fmt.Errorf("the archive has an unexpected entry %q", entry)
	if strings.ContainsRune(entry, 0) || strings.Contains(entry, "\\") || path.IsAbs(entry) {
		return "", bad
	}
	for _, seg := range strings.Split(entry, "/") {
		if seg == ".." {
			return "", bad
		}
	}
	first, rest, _ := strings.Cut(path.Clean(entry), "/")
	if first != base {
		return "", bad
	}
	rel := filepath.FromSlash(path.Join(name, rest))
	if !filepath.IsLocal(rel) {
		return "", bad
	}
	return rel, nil
}

func writeRootFile(root *os.Root, rel string, r io.Reader, mode fs.FileMode) error {
	if d := filepath.Dir(rel); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	// Replace, never write through: an existing link there stays untouched.
	if st, err := root.Lstat(rel); err == nil {
		if st.IsDir() {
			return fmt.Errorf("%s is a directory", rel)
		}
		if err := root.Remove(rel); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeTar archives local as base, regular files and directories only.
func writeTar(w io.Writer, local, base string, warn io.Writer) (int, error) {
	files, entries, left := 0, 0, int64(cpMaxBytes)
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(local, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entries++; entries > cpMaxEntries {
			return fmt.Errorf("more than %d files", cpMaxEntries)
		}
		rel, err := filepath.Rel(local, p)
		if err != nil {
			return err
		}
		name := path.Join(base, filepath.ToSlash(rel))
		switch {
		case d.IsDir():
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755})
		case !d.Type().IsRegular():
			fmt.Fprintf(warn, "skipped %s: not a regular file\n", p)
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if left -= st.Size(); left < 0 {
			return fmt.Errorf("more than %d MiB", cpMaxBytes>>20)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: st.Size(), Mode: int64(st.Mode().Perm()), ModTime: st.ModTime()}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, f); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		files++
		return nil
	})
	if err != nil {
		return files, err
	}
	return files, tw.Close()
}

// limitWriter keeps the first bytes and drops the rest.
type limitWriter struct {
	w    io.Writer
	left int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n > l.left {
		p = p[:l.left]
	}
	l.left -= len(p)
	if len(p) > 0 {
		if _, err := l.w.Write(p); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func init() {
	rootCmd.AddCommand(cpCmd)
	addExecTargetFlags(cpCmd, &cpFlags)
}

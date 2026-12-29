package backup

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, 15, 16, 17, 4096, 64*1024 - 1, 64 * 1024, 200_003} {
		plain := randBytes(t, n)
		var ct bytes.Buffer
		if err := Encrypt(&ct, bytes.NewReader(plain), "k3y"); err != nil {
			t.Fatalf("n=%d encrypt: %v", n, err)
		}
		if bytes.Contains(ct.Bytes(), plain) && n > 16 {
			t.Fatalf("n=%d ciphertext contains plaintext", n)
		}
		if !IsEncrypted(ct.Bytes()) {
			t.Fatalf("n=%d ciphertext lacks the salted header", n)
		}
		r, err := NewDecryptReader(bytes.NewReader(ct.Bytes()), "k3y")
		if err != nil {
			t.Fatalf("n=%d decrypt: %v", n, err)
		}
		got, err := io.ReadAll(iotest1(r))
		if err != nil {
			t.Fatalf("n=%d read: %v", n, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("n=%d round trip mismatch (got %d bytes)", n, len(got))
		}
	}
}

// iotest1 reads one byte at a time to exercise the buffering edges.
func iotest1(r io.Reader) io.Reader { return oneByte{r} }

type oneByte struct{ r io.Reader }

func (o oneByte) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

// Every dump written before encryption shipped is a bare gzip stream; the
// download handler must not mistake it for ciphertext.
func TestIsEncryptedLegacyGzipIsPlaintext(t *testing.T) {
	t.Parallel()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte("CREATE TABLE t (id int);\n"))
	_ = w.Close()
	if IsEncrypted(gz.Bytes()) {
		t.Fatal("legacy gzip dump detected as encrypted")
	}
}

func TestDecryptWithWrongKeyDoesNotYieldPlaintext(t *testing.T) {
	t.Parallel()
	var ct bytes.Buffer
	if err := Encrypt(&ct, strings.NewReader(strings.Repeat("row\n", 1000)), "right"); err != nil {
		t.Fatal(err)
	}
	r, err := NewDecryptReader(bytes.NewReader(ct.Bytes()), "wrong")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err == nil && bytes.Equal(got, []byte(strings.Repeat("row\n", 1000))) {
		t.Fatal("wrong key decrypted to the plaintext")
	}
}

// The backup CronJob computes the keyId with
// printf 'kuso-backup-key:%s' "$KEY" | sha256sum | cut -c1-16.
func TestKeyIDMatchesChartShell(t *testing.T) {
	t.Parallel()
	if got := KeyID("k3y"); got != "39b4f4e1f06d2c13" {
		t.Errorf("KeyID = %s", got)
	}
}

// The CronJob encrypts with the openssl CLI; the server must read that
// and openssl must read ours. Skipped when no OpenSSL 3 or newer is present.
func TestOpenSSLCompatibility(t *testing.T) {
	t.Parallel()
	bin := requireOpenSSL(t)
	plain := randBytes(t, 100_001)
	args := []string{"enc", "-aes-256-cbc", "-pbkdf2", "-iter", strconv.Itoa(PBKDF2Iter), "-md", "sha256", "-pass", "env:BACKUP_ENCRYPTION_KEY"}
	env := append(os.Environ(), "BACKUP_ENCRYPTION_KEY=s3cret")

	enc := exec.Command(bin, append(args, "-salt")...)
	enc.Env, enc.Stdin = env, bytes.NewReader(plain)
	ct, err := enc.Output()
	if err != nil {
		t.Fatalf("openssl encrypt: %v", err)
	}
	if !IsEncrypted(ct) {
		t.Fatal("openssl output lacks the salted header")
	}
	r, err := NewDecryptReader(bytes.NewReader(ct), "s3cret")
	if err != nil {
		t.Fatalf("decrypt openssl output: %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("openssl→go mismatch: err=%v len=%d", err, len(got))
	}

	var ours bytes.Buffer
	if err := Encrypt(&ours, bytes.NewReader(plain), "s3cret"); err != nil {
		t.Fatal(err)
	}
	dec := exec.Command(bin, append(args, "-d")...)
	dec.Env, dec.Stdin = env, bytes.NewReader(ours.Bytes())
	back, err := dec.Output()
	if err != nil || !bytes.Equal(back, plain) {
		t.Fatalf("go→openssl mismatch: err=%v len=%d", err, len(back))
	}
}

// Encrypt writes r to w in the openssl format crypt.go decrypts; production
// encryption happens in the backup image, this is the test-side producer.
func Encrypt(w io.Writer, r io.Reader, passphrase string) error {
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("salt: %w", err)
	}
	key, iv, err := deriveKeyIV(passphrase, salt)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("cipher: %w", err)
	}
	enc := cipher.NewCBCEncrypter(block, iv)
	if _, err := w.Write(append([]byte(saltMagic), salt...)); err != nil {
		return err
	}
	buf := make([]byte, 64*1024)
	var pending []byte
	for {
		n, rerr := r.Read(buf)
		pending = append(pending, buf[:n]...)
		if full := len(pending) / aes.BlockSize * aes.BlockSize; full > 0 && rerr == nil {
			// Hold back the tail so the final block can be padded.
			if full == len(pending) {
				full -= aes.BlockSize
			}
			out := make([]byte, full)
			enc.CryptBlocks(out, pending[:full])
			if _, err := w.Write(out); err != nil {
				return err
			}
			pending = append(pending[:0], pending[full:]...)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	pad := aes.BlockSize - len(pending)%aes.BlockSize
	pending = append(pending, bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(pending))
	enc.CryptBlocks(out, pending)
	_, err = w.Write(out)
	return err
}

func TestEncryptReader_RoundTrip(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, 16, 64 * 1024, 64*1024 + 1, 200_000} {
		plain := bytes.Repeat([]byte{7}, n)
		enc, err := NewEncryptReader(bytes.NewReader(plain), "k")
		if err != nil {
			t.Fatal(err)
		}
		dec, err := NewDecryptReader(enc, "k")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(dec)
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d bytes: got %d back, %v", n, len(got), err)
		}
	}
}

// A download cut short must not be sealed as if it had ended there.
func TestEncryptReader_CutShort(t *testing.T) {
	t.Parallel()
	enc, err := NewEncryptReader(io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF)), "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(enc); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want the cut reported", err)
	}
}

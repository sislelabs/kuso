package nodejoin

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net"
	"net/url"
	"time"
)

// CertKeyPin returns the curl --pinnedpubkey value for the first certificate
// in a PEM chain, or "" when it holds none.
func CertKeyPin(chainPEM []byte) string {
	block, _ := pem.Decode(chainPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return keyPin(cert)
}

func keyPin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
}

// ServesPin reports whether publicURL presents the key ownPin names. It is
// false behind a proxy that terminates TLS (Cloudflare, a load balancer): the
// new VM sees the proxy's certificate, so a pin on ours would refuse the join.
func ServesPin(ctx context.Context, publicURL, ownPin string) bool {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" || ownPin == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// The key is compared with our own, which says more than a chain check.
	d := tls.Dialer{Config: &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: true}} // #nosec G402
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return false
	}
	defer conn.Close()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return false
	}
	peers := tc.ConnectionState().PeerCertificates
	return len(peers) > 0 && keyPin(peers[0]) == ownPin
}

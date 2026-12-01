package handlers

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"kuso/server/internal/kube"
)

const (
	// summaryTTL bounds how long a card lives without any of its objects
	// changing: CPU and memory numbers and "stuck for 10 minutes" move with
	// time alone. metrics-server has nothing newer than this either.
	summaryTTL = 15 * time.Second
	// summaryBuildTimeout bounds one shared card build.
	summaryBuildTimeout = 15 * time.Second
	summaryBodies       = 8
)

// summaryCard is one project's encoded summary item. Cards hold nothing that
// depends on the caller, so every caller who may see the project shares it.
type summaryCard struct {
	stamp string
	at    time.Time
	json  []byte
	sum   [sha256.Size]byte
}

type summaryBody struct {
	etag string
	gz   []byte
}

// summaryCache keeps cards until their project's data changes, and the last
// few compressed responses.
type summaryCache struct {
	mu     sync.Mutex
	cards  map[string]summaryCard
	bodies []summaryBody
	sf     singleflight.Group
}

// card returns the project's card for stamp, building it once for everyone
// who asks. An empty stamp (informers still syncing) is never cached.
func (c *summaryCache) card(ctx context.Context, project, stamp string, build func(context.Context) (item projectSummaryItem, whole bool)) summaryCard {
	if e, ok := c.fresh(project, stamp); ok {
		return e
	}
	run := func(ctx context.Context) summaryCard {
		item, whole := build(ctx)
		e := summaryCard{stamp: stamp, at: time.Now()}
		b, err := json.Marshal(item)
		if err != nil {
			b, whole = []byte("null"), false
		}
		e.json = stripCRServerFields(b)
		e.sum = sha256.Sum256(e.json)
		if whole && stamp != "" {
			c.put(project, e)
		}
		return e
	}
	if stamp == "" {
		return run(ctx)
	}
	v, _, _ := c.sf.Do(project+"|"+stamp, func() (any, error) {
		// The flight this caller just missed may have filled it.
		if e, ok := c.fresh(project, stamp); ok {
			return e, nil
		}
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryBuildTimeout)
		defer cancel()
		return run(bctx), nil
	})
	return v.(summaryCard)
}

func (c *summaryCache) fresh(project, stamp string) (summaryCard, bool) {
	if stamp == "" {
		return summaryCard{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cards[project]
	return e, ok && e.stamp == stamp && time.Since(e.at) < summaryTTL
}

func (c *summaryCache) put(project string, e summaryCard) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cards == nil {
		c.cards = map[string]summaryCard{}
	}
	for k, old := range c.cards {
		if time.Since(old.at) > 10*summaryTTL {
			delete(c.cards, k)
		}
	}
	c.cards[project] = e
}

// write answers with the cards, or 304 when the client already has them.
func (c *summaryCache) write(w http.ResponseWriter, r *http.Request, cards []summaryCard) {
	h := sha256.New()
	n := 3
	for i := range cards {
		h.Write(cards[i].sum[:])
		n += len(cards[i].json) + 1
	}
	etag := `W/"` + base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:18]) + `"`
	hd := w.Header()
	hd.Set("ETag", etag)
	hd.Set("Cache-Control", "private, no-cache")
	hd.Add("Vary", "Authorization")
	hd.Add("Vary", "Cookie")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	hd.Set("Content-Type", "application/json")
	body := func() []byte {
		var b bytes.Buffer
		b.Grow(n)
		b.WriteByte('[')
		for i := range cards {
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(cards[i].json)
		}
		b.WriteString("]\n")
		return b.Bytes()
	}
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		_, _ = w.Write(body())
		return
	}
	v, _, _ := c.sf.Do("body|"+etag, func() (any, error) {
		if gz := c.gzipped(etag); gz != nil {
			return gz, nil
		}
		var b bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&b, 5)
		_, _ = zw.Write(body())
		_ = zw.Close()
		c.keep(etag, b.Bytes())
		return b.Bytes(), nil
	})
	// compressJSON leaves a response with an encoding alone.
	hd.Set("Content-Encoding", "gzip")
	hd.Add("Vary", "Accept-Encoding")
	_, _ = w.Write(v.([]byte))
}

func (c *summaryCache) gzipped(etag string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.bodies {
		if b.etag == etag {
			return b.gz
		}
	}
	return nil
}

func (c *summaryCache) keep(etag string, gz []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.bodies) >= summaryBodies {
		c.bodies = append([]summaryBody(nil), c.bodies[1:]...)
	}
	c.bodies = append(c.bodies, summaryBody{etag: etag, gz: gz})
}

func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		if t = strings.TrimSpace(t); t == etag || t == "*" || "W/"+t == etag {
			return true
		}
	}
	return false
}

// summaryStamp identifies what a project's card is built from, "" while the
// informers can't say.
func summaryStamp(kc *kube.Client, homeNS string, p *kube.KusoProject) string {
	if kc == nil || kc.Cache == nil {
		return ""
	}
	ns := p.Spec.Namespace
	if ns == "" {
		ns = homeNS
	}
	v := kc.Cache.ProjectDataVersion(ns, p.Name)
	if v == "" || p.ResourceVersion == "" {
		return ""
	}
	return string(p.UID) + "/" + p.ResourceVersion + "/" + v
}

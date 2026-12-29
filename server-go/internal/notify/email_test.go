package notify

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"testing"

	"kuso/server/internal/db"
)

// mailServer is a loopback SMTP stub. rcpt answers each recipient.
type mailServer struct {
	addr string
	mu   sync.Mutex
	from string
	rcpt map[string]string // address -> refusal
	to   []string
	mail []string
}

func newMailServer(t *testing.T, refusals map[string]string) *mailServer {
	t.Helper()
	allowLoopbackDial(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	m := &mailServer{addr: ln.Addr().String(), rcpt: refusals}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mailServer) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 stub")
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return
		}
		l = strings.TrimSpace(l)
		m.mu.Lock()
		switch {
		case strings.HasPrefix(l, "MAIL FROM:"):
			m.from = strings.TrimPrefix(l, "MAIL FROM:")
			say("250 ok")
		case strings.HasPrefix(l, "RCPT TO:"):
			addr := strings.Trim(strings.TrimPrefix(l, "RCPT TO:"), "<>")
			if no := m.rcpt[addr]; no != "" {
				say(no)
			} else {
				m.to = append(m.to, addr)
				say("250 ok")
			}
		case l == "DATA":
			say("354 go")
			data := ""
			for {
				d, err := br.ReadString('\n')
				if err != nil || d == ".\r\n" {
					break
				}
				data += strings.TrimPrefix(d, ".")
			}
			m.mail = append(m.mail, data)
			say("250 queued")
		case l == "QUIT": // hangs up without an answer
			m.mu.Unlock()
			return
		default:
			say("250 stub")
		}
		m.mu.Unlock()
	}
}

func (m *mailServer) config(from, to string) map[string]any {
	host, port, _ := net.SplitHostPort(m.addr)
	return map[string]any{"host": host, "port": port, "from": from, "to": to}
}

const noSuchUser = "550 5.1.1 no such user"

func TestEmail_OneRefusedRecipientDoesNotStopTheOthers(t *testing.T) {
	d := openNotifyTestDB(t)
	ctx := context.Background()
	disp := New(d, quietLogger(), 0)
	send := func(refusals map[string]string) (*mailServer, outboxState, error) {
		m := newMailServer(t, refusals)
		ch := db.Notification{ID: "mail", Enabled: true, Type: "email", Config: m.config("kuso@ex.com", "ops@ex.com, left@ex.com")}
		disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) { return ch, nil }
		if _, err := d.DB.Exec(`DELETE FROM "NotificationOutbox"`); err != nil {
			t.Fatal(err)
		}
		row := enqueueBuildFailed(t, d, "mail")
		if _, err := disp.drainOne(ctx, func() {}); err != nil {
			t.Fatal(err)
		}
		st := readOutboxRow(t, d, row)
		return m, st, disp.SendDirect(ctx, &ch, Event{Title: "test"})
	}

	m, st, err := send(map[string]string{"left@ex.com": noSuchUser})
	if len(m.mail) != 2 || !slices.Equal(m.to, []string{"ops@ex.com", "ops@ex.com"}) {
		t.Errorf("%d mails to %v, want one per send to ops@", len(m.mail), m.to)
	}
	if !st.delivered {
		t.Errorf("row %+v: it would be sent to ops@ again", st)
	}
	if err == nil || !strings.Contains(err.Error(), "left@ex.com") || strings.Contains(err.Error(), "ops@ex.com") {
		t.Errorf("test send: err = %v, want it to name left@ alone", err)
	}

	m, st, _ = send(map[string]string{"left@ex.com": noSuchUser, "ops@ex.com": noSuchUser})
	if len(m.mail) != 0 || st.delivered || st.attempts < db.MaxOutboxAttempts {
		t.Errorf("everyone refused for good: %d mails, row %+v; want it given up", len(m.mail), st)
	}
	_, st, _ = send(map[string]string{"left@ex.com": noSuchUser, "ops@ex.com": "451 greylisted"})
	if st.delivered || st.attempts != 1 {
		t.Errorf("one may be taken later: row %+v, want a retry", st)
	}
}

func TestEmail_Message(t *testing.T) {
	m := newMailServer(t, nil)
	disp := New(nil, quietLogger(), 0)
	long := strings.Repeat("ж", 1500)
	cfg := m.config(`"kuso alerts" <kuso@ex.com>`, `"Ops, Sofia" <ops@ex.com>, dev@ex.com`)
	if err := disp.sendEmailSync(context.Background(), cfg, Event{Title: strings.Repeat("Сборката се провали ", 80), Body: long + "\n.dot"}); err != nil {
		t.Fatalf("a hang-up on QUIT must not count as a failure: %v", err)
	}
	if m.from != "<kuso@ex.com>" || !slices.Equal(m.to, []string{"ops@ex.com", "dev@ex.com"}) {
		t.Errorf("envelope %s -> %v", m.from, m.to)
	}
	for _, l := range strings.Split(m.mail[0], "\r\n") {
		if len(l) > 998 {
			t.Errorf("a line of %d characters", len(l))
		}
	}
	msg, err := mail.ReadMessage(strings.NewReader(m.mail[0]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := msg.Header.Date(); err != nil {
		t.Errorf("Date: %v", err)
	}
	if id := msg.Header.Get("Message-ID"); !strings.HasSuffix(id, "@ex.com>") || msg.Header.Get("MIME-Version") != "1.0" {
		t.Errorf("Message-ID %q, MIME-Version %q", id, msg.Header.Get("MIME-Version"))
	}
	if from, err := msg.Header.AddressList("From"); err != nil || from[0].Name != "kuso alerts" {
		t.Errorf("From = %v, %v", from, err)
	}
	if to, err := msg.Header.AddressList("To"); err != nil || len(to) != 2 || to[0].Name != "Ops, Sofia" {
		t.Errorf("To = %v, %v", to, err)
	}
	if s, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); err != nil || !strings.Contains(s, strings.Repeat("Сборката се провали ", 79)) {
		t.Errorf("Subject = %q, %v", s, err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil || !strings.Contains(string(body), long) || !strings.Contains(string(body), "\n.dot") {
		t.Errorf("body = %q, %v", body, err)
	}
}

func TestSMTPPort(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   any
		want string
	}{{nil, "587"}, {"", "587"}, {"465", "465"}, {float64(465), "465"}, {"smtp", ""}, {float64(4.5), ""}, {float64(70000), ""}, {"0", ""}, {true, ""}} {
		if got, err := SMTPPort(c.in); got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("SMTPPort(%v) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

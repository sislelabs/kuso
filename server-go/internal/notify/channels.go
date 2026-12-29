package notify

// channels.go holds the non-Discord/non-webhook delivery channels:
// Slack, Mattermost, Telegram, Pushover (all JSON-POST APIs) and
// Email (SMTP). Each exposes a `<kind>Sync` sender returning the
// upstream error so the Test endpoint and the outbox retry loop both
// surface real failures.
//
// Slack and Mattermost both accept Slack's "incoming webhook" JSON
// shape — a `{text, attachments[]}` body — so they share one renderer.
// Telegram and Pushover have their own small JSON shapes. Email is a
// plain-text SMTP message.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kuso/server/internal/httpx"
)

// plainLogLines is how many trailing LogTail lines the text channels
// carry — enough to show the failing line, short enough for Pushover.
const plainLogLines = 8

// plainSummary renders an Event as a compact plain-text block used by
// the text-oriented channels (Telegram, Pushover, Email). Format:
//
//	<emoji> <Title>
//	<description / body>
//	<Field: Value> lines (full-width fields), then one line of facts
//	<last few log lines>
//	<project · service>   <time>
//	<url>
//
// limit > 0 caps the result in runes. The log tail absorbs the cut
// (keeping its LAST lines) so the scope + URL footer survives; only if
// that isn't enough is the whole text truncated.
func plainSummary(e Event, limit int) string {
	const m = markupPlain
	var head strings.Builder
	head.WriteString(severityEmoji(e) + " " + e.Title + "\n")
	desc := cardDescription(e)
	if desc != "" {
		head.WriteString(discordToMarkup(expandTimes(desc, m), m) + "\n")
	}
	if diag := diagnosisText(e.Classification, m, false); diag != "" {
		head.WriteString(diag + "\n")
	}
	for _, f := range e.Fields {
		if f.Inline || f.Name == "" || f.Value == "" {
			continue
		}
		head.WriteString(f.Name + ": " + discordToMarkup(expandTimes(f.Value, m), m) + "\n")
	}
	if facts := factsLine(e.Fields, m); facts != "" {
		head.WriteString(expandTimes(facts, m) + "\n")
	}

	var foot strings.Builder
	scope := e.Project
	if e.Service != "" {
		scope += " · " + e.Service
	}
	when := e.Timestamp.UTC().Format(time.RFC1123)
	if scope != "" {
		foot.WriteString("\n" + scope + "   " + when + "\n")
	} else {
		foot.WriteString("\n" + when + "\n")
	}
	if links := linksLine(e, m); links != "" {
		foot.WriteString(links + "\n")
	} else if abs := absoluteURL(e.URL); abs != "" {
		foot.WriteString(abs + "\n")
	}

	logs := ""
	if tail := strings.TrimSpace(e.LogTail); tail != "" {
		lines := strings.Split(tail, "\n")
		if len(lines) > plainLogLines {
			lines = lines[len(lines)-plainLogLines:]
		}
		logs = "\n" + strings.Join(lines, "\n") + "\n"
		if limit > 0 {
			room := limit - len([]rune(head.String())) - len([]rune(foot.String()))
			logs = keepTailRunes(logs, room)
		}
	}
	out := strings.TrimRight(head.String()+logs+foot.String(), "\n")
	if limit > 0 {
		out = truncateRunes(out, limit)
	}
	return out
}

// keepTailRunes keeps the last max runes of s, prefixing "…" when it
// cut, or returns "" when there's no useful room.
func keepTailRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max < 16 {
		return ""
	}
	return "\n…" + string(r[len(r)-(max-2):])
}

// severityEmoji is the text-channel counterpart of discordColor.
func severityEmoji(e Event) string {
	switch eventTone(e) {
	case toneError:
		return "🔴"
	case toneWarn:
		return "🟠"
	case toneSuccess:
		return "🟢"
	case toneNeutral:
		return "⚪"
	default:
		return "🔵"
	}
}

// --- Slack / Mattermost ---------------------------------------------

// slackPayload builds the Slack "incoming webhook" body. Mattermost
// accepts the same shape, so both channels reuse this; m is markupSlack or
// markupMattermost. The colour bar comes from the same severity logic as the
// Discord embed.
func slackPayload(e Event, m markup) map[string]any {
	desc := escapeText(cardDescription(e), m)
	desc = discordToMarkup(expandTimes(desc, m), m)
	title := escapeText(e.Title, m)
	texts := make([]EventField, len(e.Fields))
	for i, f := range e.Fields {
		f.Name, f.Value = escapeText(f.Name, m), escapeText(f.Value, m)
		texts[i] = f
	}
	e.Fields = texts
	if diag := escapeText(diagnosisText(e.Classification, m, false), m); diag != "" {
		desc = strings.TrimSpace(desc + "\n" + diag)
	}
	att := map[string]any{
		"fallback": title,
		"color":    slackColor(e),
		"title":    title,
		"text":     desc,
		"ts":       e.Timestamp.UTC().Unix(),
	}
	if abs := absoluteURL(e.URL); abs != "" {
		att["title_link"] = abs
	}
	fields := make([]map[string]any, 0, len(e.Fields))
	for _, f := range e.Fields {
		if f.Inline || f.Name == "" || f.Value == "" {
			continue
		}
		fields = append(fields, map[string]any{
			"title": truncateRunes(f.Name, 256),
			"value": truncateRunes(discordToMarkup(expandTimes(f.Value, m), m), 1024),
		})
	}
	if len(fields) > 0 {
		att["fields"] = fields
	}
	footer := e.Footer
	if footer == "" {
		footer = instanceHost()
	}
	if footer != "" {
		att["footer"] = footer
	}
	text := desc
	if tail := strings.TrimSpace(e.LogTail); tail != "" && !isCompact(e) {
		// Slack renders triple-backtick as a monospace block.
		text = strings.TrimSpace(text + "\n" + codeFence(escapeText(strings.TrimSpace(keepTailRunes(tail, 2000)), m)))
	}
	var last []string
	if facts := factsLine(e.Fields, m); facts != "" {
		last = append(last, expandTimes(facts, m))
	}
	if links := linksLine(e, m); links != "" {
		last = append(last, links)
	}
	if len(last) > 0 {
		text = strings.TrimSpace(text + "\n" + strings.Join(last, " · "))
	}
	att["text"] = text
	return map[string]any{
		"text":        severityEmoji(e) + " " + title,
		"attachments": []map[string]any{att},
	}
}

// slackColor returns a hex colour string for the Slack attachment bar,
// matching discordColor.
func slackColor(e Event) string {
	return fmt.Sprintf("#%06X", discordColor(e))
}

// sendSlackSync posts the Slack/Mattermost incoming-webhook payload.
func (d *Dispatcher) sendSlackSync(ctx context.Context, url string, e Event, m markup) error {
	return d.postSync(ctx, url, slackPayload(e, m), nil)
}

// --- Telegram -------------------------------------------------------

// telegramMaxRunes stays under Telegram's 4096, which may count an emoji as
// two.
const telegramMaxRunes = 4000

// sendTelegramSync posts to the Telegram Bot API sendMessage method.
// Config carries {botToken, chatId}. The message is plain text (no
// parse_mode) so a stray markdown/HTML char in a log tail can't break
// rendering or get rejected.
func (d *Dispatcher) sendTelegramSync(ctx context.Context, botToken, chatID string, e Event) error {
	if botToken == "" || chatID == "" {
		return fmt.Errorf("telegram channel needs botToken and chatId")
	}
	api := "https://api.telegram.org/bot" + url.PathEscape(botToken) + "/sendMessage"
	body := map[string]any{
		"chat_id":                  chatID,
		"text":                     plainSummary(e, telegramMaxRunes),
		"disable_web_page_preview": true,
	}
	// The bot token is embedded in `api`, and Go's http client formats
	// failed requests as `Post "<url>": …` — so an unredacted error would
	// leak the token into logs AND the outbox lastError column. Scrub the
	// token from any error before it escapes this function.
	if err := d.postSync(ctx, api, body, nil); err != nil {
		var ue *upstreamError
		if errors.As(err, &ue) {
			scrubbed := *ue
			scrubbed.Body = redact(ue.Body)
			if id := migratedChatID(ue.Body); id != 0 {
				scrubbed.Body = fmt.Sprintf("the group became a supergroup; set this channel's chat ID to %d", id)
			}
			return &scrubbed
		}
		return fmt.Errorf("%s", redact(err.Error()))
	}
	return nil
}

// migratedChatID is the id Telegram gives a group that became a supergroup.
// Messages to the old one are refused for good.
func migratedChatID(reply string) int64 {
	var r struct {
		Parameters struct {
			MigrateToChatID int64 `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal([]byte(reply), &r)
	return r.Parameters.MigrateToChatID
}

// --- Pushover -------------------------------------------------------

// sendPushoverSync posts to the Pushover messages API. Config carries
// {token (application API token), user (user/group key)}. Pushover
// priority is derived from severity: error → 1 (high), else 0.
func (d *Dispatcher) sendPushoverSync(ctx context.Context, token, user string, e Event) error {
	if token == "" || user == "" {
		return fmt.Errorf("pushover channel needs token and user")
	}
	priority := 0
	if e.Severity == "error" {
		priority = 1
	}
	body := map[string]any{
		"token":    token,
		"user":     user,
		"title":    truncateRunes(e.Title, 250),
		"message":  plainSummary(e, 1024),
		"priority": priority,
	}
	if abs := absoluteURL(e.URL); abs != "" {
		body["url"] = abs
		body["url_title"] = "Open in kuso"
	}
	return d.postSync(ctx, "https://api.pushover.net/1/messages.json", body, nil)
}

// --- Email (SMTP) ---------------------------------------------------

// sendEmailSync delivers an Event as a plain-text email over SMTP.
// Config carries {host, port, username, password, from, to}. Port 465
// is SMTPS (TLS from the first byte); on any other port STARTTLS is used
// when the server offers it. `to` may be a comma-separated list; an address
// the server refuses doesn't keep the mail from the others, but is reported.
func (d *Dispatcher) sendEmailSync(ctx context.Context, cfg map[string]any, e Event) error {
	host, _ := cfg["host"].(string)
	from, _ := cfg["from"].(string)
	toRaw, _ := cfg["to"].(string)
	username, _ := cfg["username"].(string)
	password, _ := cfg["password"].(string)
	if host == "" || from == "" || toRaw == "" {
		return fmt.Errorf("email channel needs host, from and to")
	}
	port, err := SMTPPort(cfg["port"])
	if err != nil {
		return fmt.Errorf("email channel needs a valid port: %w", err)
	}
	sender := &mail.Address{Address: from}
	if a, err := mail.ParseAddress(from); err == nil {
		sender = a
	}
	recipients, header := splitRecipients(toRaw)
	if len(recipients) == 0 {
		return fmt.Errorf("email channel has no valid recipients")
	}

	var auth smtp.Auth
	if username != "" {
		auth = smtp.PlainAuth("", username, password, host)
	}

	msg := emailMessage(sender, header, severityEmoji(e)+" "+e.Title, plainSummary(e, 0))
	if err := smtpSendMail(ctx, host, port, port == "465", auth, sender.Address, recipients, msg); err != nil {
		// Context cancellation closes the conn mid-conversation, which
		// surfaces as an opaque I/O error — report the cancellation.
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return fmt.Errorf("smtp: %w", err)
	}
	return nil
}

// SMTPPort reads a channel's port, text or a JSON number; empty is 587.
func SMTPPort(v any) (string, error) {
	s := ""
	switch p := v.(type) {
	case nil:
	case string:
		s = strings.TrimSpace(p)
	case float64:
		s = strconv.FormatFloat(p, 'f', -1, 64)
	default:
		return "", fmt.Errorf("port %v is not a number", v)
	}
	if s == "" {
		return "587", nil
	}
	if n, err := strconv.ParseUint(s, 10, 16); err != nil || n == 0 {
		return "", fmt.Errorf("port %q is not between 1 and 65535", s)
	}
	return s, nil
}

// splitRecipients reads the comma-separated "to" of a channel: the bare
// addresses for the envelope, and how the To header shows them.
func splitRecipients(raw string) (addrs, header []string) {
	if list, err := mail.ParseAddressList(raw); err == nil {
		for _, a := range list {
			addrs = append(addrs, a.Address)
			header = append(header, headerAddress(a))
		}
		return addrs, header
	}
	for _, r := range strings.Split(raw, ",") {
		if r = strings.TrimSpace(r); r != "" {
			addrs = append(addrs, r)
		}
	}
	return addrs, addrs
}

func headerAddress(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	return a.String()
}

// emailMessage renders a plain-text mail. Quoted-printable keeps every line
// under the 998 characters SMTP allows; log lines are often longer.
func emailMessage(from *mail.Address, to []string, subject, body string) []byte {
	_, domain, _ := strings.Cut(from.Address, "@")
	var b bytes.Buffer
	for _, h := range [][2]string{
		{"From", headerAddress(from)},
		{"To", strings.Join(to, ",\r\n ")},
		{"Subject", strings.ReplaceAll(mime.BEncoding.Encode("UTF-8", subject), "?= =?", "?=\r\n =?")},
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", "<" + rand.Text() + "@" + cmp.Or(domain, "kuso") + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=UTF-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = io.WriteString(qp, body+"\n") // a bytes.Buffer takes every write
	_ = qp.Close()
	return b.Bytes()
}

// refusedRecipientsError: the mail server turned down some addresses.
type refusedRecipientsError struct {
	refused []string // "<address>: <answer>"
	// sent: the others got the mail, so it must not be sent again.
	sent bool
	// final: no address may be taken later (every answer was a 5xx).
	final bool
}

func (e *refusedRecipientsError) Error() string {
	who := "every recipient"
	if e.sent {
		who = "some recipients"
	}
	return "the mail server refused " + who + ": " + strings.Join(e.refused, "; ")
}

// smtpIsReservedIP guards the SMTP dial against reserved/private
// targets. It's an overridable seam so the tear-down tests (which must
// dial a loopback stub) can relax it; production always uses the shared
// httpx policy.
var smtpIsReservedIP = httpx.IsReservedIP

// smtpSendMail is smtp.SendMail with a context. The stdlib function
// takes none, so the previous shape ran it in a goroutine and selected
// on ctx — which returned early but LEAKED the goroutine + socket
// (SendMail kept blocking on a hung server), accumulating both across
// outbox retries. Here the dial is context-aware, the conn carries a
// hard deadline, and a watchdog closes the conn on cancellation so the
// whole SMTP conversation actually tears down.
//
// implicitTLS runs the TLS handshake before the SMTP greeting (SMTPS,
// port 465), where the server says nothing until it sees a ClientHello.
func smtpSendMail(ctx context.Context, host, port string, implicitTLS bool, auth smtp.Auth, from string, recipients []string, msg []byte) error {
	// Mirror smtp.SendMail's validateLine: addresses go verbatim into
	// MAIL FROM / RCPT TO lines, so CR/LF would inject commands.
	for _, line := range append([]string{from}, recipients...) {
		if strings.ContainsAny(line, "\r\n") {
			return fmt.Errorf("address contains CR/LF: %q", line)
		}
	}
	// SSRF defence-in-depth. The SMTP host is admin-supplied so this is
	// less exposed than the user-set HTTP webhook channels, but keep it
	// consistent with them: resolve the host and refuse to dial any IP
	// in a reserved/private range (loopback, link-local incl. cloud
	// metadata 169.254.169.254, RFC1918). We dial the *resolved* IP so
	// there's no check-then-dial rebinding gap, matching httpx's
	// SSRFSafeTransport policy. Every resolved IP must pass.
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("smtp: no IPs for host %q", host)
	}
	for _, ip := range ips {
		if smtpIsReservedIP(ip) {
			return fmt.Errorf("smtp: refusing to dial reserved address %s (%s)", ip, host)
		}
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), port))
	if err != nil {
		return err
	}
	// Hard ceiling on the whole conversation, even without a ctx
	// deadline — a server that accepts the dial then stalls mid-DATA
	// must not pin the outbox worker.
	deadline := time.Now().Add(60 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	// Watchdog: cancellation closes the conn so any blocked read/write
	// inside the smtp client returns immediately.
	watchdogDone := make(chan struct{})
	defer close(watchdogDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-watchdogDone:
		}
	}()

	if implicitTLS {
		conn = tls.Client(conn, &tls.Config{ServerName: host})
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Close()
	// STARTTLS when the server offers it, plain otherwise — same
	// opportunistic policy smtp.SendMail applied.
	if ok, _ := c.Extension("STARTTLS"); ok && !implicitTLS {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return err
		}
	}
	if auth != nil {
		if ok, _ := c.Extension("AUTH"); ok {
			if err := c.Auth(auth); err != nil {
				return err
			}
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	refused := &refusedRecipientsError{final: true}
	for _, rcpt := range recipients {
		err := c.Rcpt(rcpt)
		if err == nil {
			refused.sent = true
			continue
		}
		var answer *textproto.Error
		if !errors.As(err, &answer) {
			return err // the connection, not the address
		}
		refused.refused = append(refused.refused, rcpt+": "+answer.Error())
		refused.final = refused.final && answer.Code >= 500
	}
	if !refused.sent {
		return refused
	}
	wc, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write(msg); err != nil {
		_ = wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	// The server has the mail. A connection lost now must not send it again.
	_ = c.Quit()
	if len(refused.refused) > 0 {
		return refused
	}
	return nil
}

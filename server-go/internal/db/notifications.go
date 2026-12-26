package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Notification is a delivery channel and the events it wants. Config holds
// the channel's settings (URL, chat id, SMTP login, ...); which keys it
// needs depends on Type.
type Notification struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Enabled   bool           `json:"enabled"`
	Type      string         `json:"type"`
	Pipelines []string       `json:"pipelines"`
	Events    []string       `json:"events"`
	Config    map[string]any `json:"config"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// notificationConfigColumns maps the settings that also have a column of
// their own. Rows from before the "config" column have only these, and a
// server rolled back to that time reads only these.
var notificationConfigColumns = map[string]map[string]string{
	"webhook": {"url": "webhookUrl", "secret": "webhookSecret"},
	"slack":   {"url": "slackUrl", "channel": "slackChannel"},
	"discord": {"url": "discordUrl"},
}

const selectNotifications = `
	SELECT "id", "name", "enabled", "type", "pipelines", "events", "createdAt", "updatedAt",
		COALESCE("config", ''), COALESCE("mentions", ''),
		jsonb_strip_nulls(jsonb_build_object(
			'webhookUrl', "webhookUrl", 'webhookSecret', "webhookSecret",
			'slackUrl', "slackUrl", 'slackChannel', "slackChannel",
			'discordUrl', "discordUrl"))
	FROM "Notification"`

// ListNotifications returns the channels by name.
func (d *DB) ListNotifications(ctx context.Context) ([]Notification, error) {
	rows, err := d.QueryContext(ctx, selectNotifications+` ORDER BY "name"`)
	if err != nil {
		return nil, fmt.Errorf("db: list notifications: %w", err)
	}
	defer rows.Close()

	var channels []Notification
	for rows.Next() {
		n, err := readNotification(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("db: scan notification: %w", err)
		}
		channels = append(channels, *n)
	}
	return channels, rows.Err()
}

// FindNotification looks a channel up by id.
func (d *DB) FindNotification(ctx context.Context, id string) (*Notification, error) {
	n, err := readNotification(d.QueryRowContext(ctx, selectNotifications+` WHERE "id" = $1`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: find notification: %w", err)
	}
	return n, nil
}

// CreateNotification adds a channel and sets its timestamps.
func (d *DB) CreateNotification(ctx context.Context, n *Notification) error {
	if n.ID == "" || n.Name == "" || n.Type == "" {
		return errors.New("db: notification needs an id, a name and a type")
	}
	fields, err := notificationFields(n)
	if err != nil {
		return err
	}
	now := dbNow()
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "Notification" ("id", "createdAt", "updatedAt",
			"name", "enabled", "type", "pipelines", "events", "config", "mentions",
			"webhookUrl", "webhookSecret", "slackUrl", "slackChannel", "discordUrl")
		VALUES ($1, $2, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		append([]any{n.ID, now}, fields...)...); err != nil {
		return fmt.Errorf("db: create notification: %w", err)
	}
	n.CreatedAt, n.UpdatedAt = now.Time, now.Time
	return nil
}

// UpdateNotification overwrites the whole channel, so a changed type leaves
// no settings of the old one behind.
func (d *DB) UpdateNotification(ctx context.Context, n *Notification) error {
	fields, err := notificationFields(n)
	if err != nil {
		return err
	}
	return d.execOne(ctx, "update notification", `
		UPDATE "Notification" SET "updatedAt" = $2,
			"name" = $3, "enabled" = $4, "type" = $5, "pipelines" = $6, "events" = $7, "config" = $8, "mentions" = $9,
			"webhookUrl" = $10, "webhookSecret" = $11, "slackUrl" = $12, "slackChannel" = $13, "discordUrl" = $14
		WHERE "id" = $1`,
		append([]any{n.ID, dbNow()}, fields...)...)
}

// DeleteNotification removes a channel.
func (d *DB) DeleteNotification(ctx context.Context, id string) error {
	return d.execOne(ctx, "delete notification", `DELETE FROM "Notification" WHERE "id" = $1`, id)
}

// notificationFields returns the values both writes store, in column order
// from "name" to "discordUrl".
func notificationFields(n *Notification) ([]any, error) {
	list := func(items []string) string {
		if len(items) == 0 {
			return "[]"
		}
		b, _ := json.Marshal(items) // strings always encode
		return string(b)
	}
	object := func(key string, m map[string]any) (sql.NullString, error) {
		if len(m) == 0 {
			return sql.NullString{}, nil
		}
		b, err := json.Marshal(m)
		if err != nil {
			return sql.NullString{}, fmt.Errorf("db: encode notification %s: %w", key, err)
		}
		return sqlNullable(string(b)), nil
	}

	config, err := object("config", n.Config)
	if err != nil {
		return nil, err
	}
	var mentions sql.NullString
	if rules, ok := n.Config["mentions"].(map[string]any); ok && n.Type == "discord" {
		if mentions, err = object("mentions", rules); err != nil {
			return nil, err
		}
	}
	own := map[string]sql.NullString{}
	for key, column := range notificationConfigColumns[n.Type] {
		value, _ := n.Config[key].(string)
		own[column] = sqlNullable(value)
	}
	return []any{
		n.Name, n.Enabled, n.Type, list(n.Pipelines), list(n.Events), config, mentions,
		own["webhookUrl"], own["webhookSecret"], own["slackUrl"], own["slackChannel"], own["discordUrl"],
	}, nil
}

// readNotification reads one selectNotifications row. Settings that don't
// decode are left out rather than hiding the channel from the list.
func readNotification(scan func(...any) error) (*Notification, error) {
	var n Notification
	var pipelines, events, config, mentions string
	var columns []byte
	var created, updated dbTime
	if err := scan(&n.ID, &n.Name, &n.Enabled, &n.Type, &pipelines, &events, &created, &updated,
		&config, &mentions, &columns); err != nil {
		return nil, err
	}
	n.CreatedAt, n.UpdatedAt = created.Time, updated.Time
	_ = json.Unmarshal([]byte(pipelines), &n.Pipelines)
	_ = json.Unmarshal([]byte(events), &n.Events)
	_ = json.Unmarshal([]byte(config), &n.Config)
	if n.Config == nil {
		n.Config = map[string]any{}
	}

	own := map[string]string{}
	if err := json.Unmarshal(columns, &own); err != nil {
		return nil, err
	}
	for key, column := range notificationConfigColumns[n.Type] {
		if value, ok := own[column]; ok {
			n.Config[key] = value
		}
	}
	var rules map[string]any
	if _ = json.Unmarshal([]byte(mentions), &rules); n.Type == "discord" && len(rules) > 0 {
		n.Config["mentions"] = rules
	}
	return &n, nil
}

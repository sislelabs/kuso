package db

import (
	"context"
	"fmt"
	"slices"
)

// EditorsMayEditProductionSetting ("true"/unset) lets project editors change
// production's configuration, as they could before the production rule
// (internal/auth/production.go).
const EditorsMayEditProductionSetting = "access.editorsMayEditProduction"

// EditorsMayEditProduction is an auth.ProductionPolicy.
func (d *DB) EditorsMayEditProduction(ctx context.Context) (bool, error) {
	v, err := d.GetSetting(ctx, EditorsMayEditProductionSetting)
	return v == "true", err
}

// ProductionEditor is a user the production rule holds, and where.
type ProductionEditor struct {
	UserID   string   `json:"userId"`
	Username string   `json:"username"`
	Projects []string `json:"projects"`
}

// ProductionEditors lists the active users who are editor, and no more, on
// every environment of a project.
func (d *DB) ProductionEditors(ctx context.Context) ([]ProductionEditor, error) {
	users, err := d.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := []ProductionEditor{}
	for _, u := range users {
		if !u.IsActive {
			continue
		}
		t, err := d.ListUserTenancy(ctx, u.ID)
		if err != nil {
			return nil, fmt.Errorf("access of %s: %w", u.Username, err)
		}
		if t.InstanceRole == InstanceRoleAdmin {
			continue
		}
		roles := map[string]ProjectRole{}
		for _, m := range t.ProjectMemberships {
			if len(m.Environments) == 0 && (m.Role == ProjectRoleAdmin || m.Role == ProjectRoleEditor && roles[m.Project] == "") {
				roles[m.Project] = m.Role
			}
		}
		e := ProductionEditor{UserID: u.ID, Username: u.Username}
		for p, r := range roles {
			if r == ProjectRoleEditor {
				e.Projects = append(e.Projects, p)
			}
		}
		if len(e.Projects) > 0 {
			slices.Sort(e.Projects)
			out = append(out, e)
		}
	}
	return out, nil
}

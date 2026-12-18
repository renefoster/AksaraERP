package platform

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

type Role struct {
	ID string `json:"id" db:"id"`
	RoleInput
	Kind      api.RoleKind `json:"kind" db:"kind"`
	CreatedAt time.Time    `json:"created_at" db:"created_at"`
	UpdatedAt time.Time    `json:"updated_at" db:"updated_at"`
}

type RoleInput struct {
	Name        string   `json:"name" db:"name"`
	Description string   `json:"description" db:"description"`
	Permissions []string `json:"permissions" db:"permissions"`
}

func (in *RoleInput) Validate() error {
	in.Name, in.Description = strings.TrimSpace(in.Name), strings.TrimSpace(in.Description)
	in.Permissions = slices.Compact(slices.Sorted(slices.Values(in.Permissions)))
	if in.Permissions == nil {
		in.Permissions = []string{}
	}
	f := api.Fields{}
	f.Check(in.Name != "" && len(in.Name) <= 100, "name", "must be 1 to 100 characters")
	f.Check(len(in.Description) <= 500, "description", "must be at most 500 characters")
	return f.Err()
}

var roles = &crud.Store[Role, RoleInput, *RoleInput]{
	Entity: "role", Table: "roles", Order: "name", Search: []string{"name", "description"},
}

// changeRole checks a role before and after a change: built-in roles are fixed, every
// permission must exist, and nobody can manage permissions they do not have.
func changeRole(r *api.Router, do func(c *api.Ctx) (*Role, error)) func(*api.Ctx) (any, error) {
	covers := func(c *api.Ctx, role *Role) error {
		if !c.User.Covers([]api.Grant{{Kind: role.Kind, Permissions: role.Permissions}}) {
			return api.Forbidden("this role has permissions that you do not have")
		}
		return nil
	}
	return func(c *api.Ctx) (any, error) {
		if c.Request.PathValue("id") != "" {
			old, err := getRole(c)
			if err != nil {
				return nil, err
			}
			if old.Kind != api.Custom {
				return nil, api.Conflict("builtin_role", "built-in roles cannot be changed; create your own role instead")
			}
			if err := covers(c, old); err != nil {
				return nil, err
			}
		}
		role, err := do(c)
		if role == nil || err != nil {
			return nil, err
		}
		known := r.Permissions()
		f := api.Fields{}
		for _, p := range role.Permissions {
			f.Check(slices.Contains(known, p), "permissions", "unknown permission "+p)
		}
		if err := f.Err(); err != nil {
			return nil, err
		}
		return role, covers(c, role)
	}
}

func getRole(c *api.Ctx) (*Role, error) {
	id, err := c.ID()
	if err != nil {
		return nil, err
	}
	return roles.Get(c, id)
}

func registerRoles(r *api.Router) {
	const path, item = "/v1/roles", "/v1/roles/{id}"
	r.Handle(api.Route{Method: "GET", Path: "/v1/permissions", Permission: "role.read",
		Do: func(*api.Ctx) (any, error) { return map[string]any{"data": r.Permissions()}, nil }})
	r.Handle(api.Route{Method: "GET", Path: path, Permission: "role.read",
		Do: func(c *api.Ctx) (any, error) { return roles.List(c) }})
	r.Handle(api.Route{Method: "POST", Path: path, Permission: "role.create", Status: http.StatusCreated,
		Do: changeRole(r, roles.CreateFromBody)})
	r.Handle(api.Route{Method: "GET", Path: item, Permission: "role.read",
		Do: func(c *api.Ctx) (any, error) { return getRole(c) }})
	r.Handle(api.Route{Method: "PATCH", Path: item, Permission: "role.update",
		Do: changeRole(r, func(c *api.Ctx) (*Role, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			return roles.UpdateFromBody(c, id)
		})})
	r.Handle(api.Route{Method: "DELETE", Path: item, Permission: "role.delete",
		Do: changeRole(r, func(c *api.Ctx) (*Role, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			return nil, roles.Delete(c, id)
		})})
}

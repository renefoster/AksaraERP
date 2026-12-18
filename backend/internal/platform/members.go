package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

// Member is an account's place in one tenant. Name, email and password belong
// to the account, so a tenant can only switch the membership on or off.
// There is no delete: the audit log refers to members.
type Member struct {
	ID        string `json:"id" db:"id"`
	AccountID string `json:"account_id" db:"account_id"`
	Email     string `json:"email" db:"email"`
	Name      string `json:"name" db:"name"`
	MemberInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type MemberInput struct {
	Active bool `json:"active" db:"active"`
}

func (*MemberInput) Validate() error { return nil }

var members = &crud.Store[Member, MemberInput, *MemberInput]{
	Entity: "member", Table: "members", View: "member_list", Order: "name", Search: []string{"name", "email"}, Filters: []string{"active"},
}

func grantsOf(ctx context.Context, tx pgx.Tx, memberID string) ([]api.Grant, error) {
	rows, err := tx.Query(ctx, `
		SELECT mr.company_id::text, r.kind, r.permissions
		FROM member_roles mr JOIN roles r ON r.id = mr.role_id WHERE mr.member_id = $1`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[api.Grant])
}

// changeMember wraps every change to a member with the two rules that keep access
// safe: you cannot touch someone with more access than you, and the tenant always
// keeps an active owner.
func changeMember(do func(c *api.Ctx, id string) (any, error)) func(*api.Ctx) (any, error) {
	return func(c *api.Ctx) (any, error) {
		id, err := c.ID()
		if err != nil {
			return nil, err
		}
		if err := c.LockTenant(); err != nil {
			return nil, err
		}
		if _, err := members.Get(c, id); err != nil {
			return nil, err
		}
		grants, err := grantsOf(c, c.Tx, id)
		if err != nil {
			return nil, err
		}
		if !c.User.Covers(grants) {
			return nil, api.Forbidden("this member has more access than you")
		}
		out, err := do(c, id)
		if err != nil {
			return nil, err
		}
		var hasOwner bool
		err = c.Tx.QueryRow(c, `
			SELECT EXISTS (SELECT 1 FROM member_roles mr JOIN roles r ON r.id = mr.role_id JOIN members m ON m.id = mr.member_id
			               WHERE r.kind = 'owner' AND m.active)`).Scan(&hasOwner)
		if err != nil {
			return nil, err
		}
		if !hasOwner {
			return nil, api.Conflict("last_owner", "the tenant must keep at least one active owner")
		}
		return out, nil
	}
}

// Assignment gives a role in one company, or in the whole tenant when CompanyID is nil.
type Assignment struct {
	RoleID    string  `json:"role_id"`
	CompanyID *string `json:"company_id"`
}

// check loads the role and applies the rules shared by members and invitations.
func (a Assignment) check(c *api.Ctx) error {
	role, err := roles.Get(c, a.RoleID)
	if err != nil {
		return err
	}
	company := a.CompanyID
	if company != nil {
		id, ok := api.ParseID(*company)
		if !ok {
			return api.NotFound()
		}
		company = &id
	}
	if role.Kind == api.Owner && company != nil {
		return api.Conflict("owner_scope", "the owner role always covers the whole tenant")
	}
	if !c.User.Covers([]api.Grant{{CompanyID: company, Kind: role.Kind, Permissions: role.Permissions}}) {
		return api.Forbidden("you cannot give more access than you have")
	}
	return nil
}

func assignmentsOf(c *api.Ctx, memberID string) ([]Assignment, error) {
	rows, err := c.Tx.Query(c, `
		SELECT role_id::text, company_id::text FROM member_roles WHERE member_id = $1 ORDER BY role_id, company_id`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Assignment])
}

func getMemberRoles(c *api.Ctx) (any, error) {
	id, err := c.ID()
	if err != nil {
		return nil, err
	}
	if _, err := members.Get(c, id); err != nil {
		return nil, err
	}
	list, err := assignmentsOf(c, id)
	return map[string]any{"data": list}, err
}

// setMemberRoles replaces all roles of a member.
func setMemberRoles(c *api.Ctx, id string) (any, error) {
	var in struct {
		Data []Assignment `json:"data"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	before, err := assignmentsOf(c, id)
	if err != nil {
		return nil, err
	}
	if _, err := c.Tx.Exec(c, `DELETE FROM member_roles WHERE member_id = $1`, id); err != nil {
		return nil, err
	}
	for _, a := range in.Data {
		if err := a.check(c); err != nil {
			return nil, err
		}
		if err := addRole(c, c.Tx, c.User.TenantID, id, a); err != nil {
			return nil, err
		}
	}
	after, err := assignmentsOf(c, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"data": after}, c.Audit("set_roles", "member", id, before, after)
}

func addRole(ctx context.Context, tx pgx.Tx, tenantID, memberID string, a Assignment) error {
	_, err := tx.Exec(ctx, `INSERT INTO member_roles (tenant_id, member_id, role_id, company_id) VALUES ($1, $2, $3, $4)`,
		tenantID, memberID, a.RoleID, a.CompanyID)
	return err
}

func registerMembers(r *api.Router) {
	const path, item = "/v1/members", "/v1/members/{id}"
	r.Handle(api.Route{Method: "GET", Path: path, Permission: "member.read",
		Do: func(c *api.Ctx) (any, error) { return members.List(c) }})
	r.Handle(api.Route{Method: "GET", Path: item, Permission: "member.read",
		Do: func(c *api.Ctx) (any, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			return members.Get(c, id)
		}})
	r.Handle(api.Route{Method: "PATCH", Path: item, Permission: "member.update",
		Do: changeMember(func(c *api.Ctx, id string) (any, error) { return members.UpdateFromBody(c, id) })})
	r.Handle(api.Route{Method: "GET", Path: item + "/roles", Permission: "member.read", Do: getMemberRoles})
	r.Handle(api.Route{Method: "PUT", Path: item + "/roles", Permission: "member.assign_roles", Do: changeMember(setMemberRoles)})
}

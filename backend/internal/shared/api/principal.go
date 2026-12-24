package api

import (
	"slices"
	"strings"
)

// RoleKind says how a role gets its permissions. All kinds except custom are
// computed, so they include the permissions of modules added later.
type RoleKind string

const (
	Owner  RoleKind = "owner"  // everything
	Admin  RoleKind = "admin"  // everything not sensitive, and cannot manage owners
	Viewer RoleKind = "viewer" // every permission ending in .read that is not sensitive
	Custom RoleKind = "custom" // the listed permissions
)

// Sensitive reports whether an entity or permission holds private data such as salaries.
// Its name starts with "sensitive.". Only owners have these permissions by themselves,
// everyone else needs a custom role, the session needs two-factor login, and the audit log
// keeps no values. The router checks the session by the route's permission or its NeedsMFA,
// so never return private data from a route with neither.
func Sensitive(name string) bool { return strings.HasPrefix(name, "sensitive.") }

// Grant is one role held by a member. A nil CompanyID covers the whole tenant.
type Grant struct {
	CompanyID   *string  `json:"company_id"`
	Kind        RoleKind `json:"kind"`
	Permissions []string `json:"permissions"`
}

func (g Grant) Has(perm string) bool {
	switch g.Kind {
	case Owner:
		return true
	case Admin:
		return !Sensitive(perm)
	case Viewer:
		return strings.HasSuffix(perm, ".read") && !Sensitive(perm)
	}
	return slices.Contains(g.Permissions, perm)
}

func (g Grant) covers(companyID string) bool { return g.CompanyID == nil || *g.CompanyID == companyID }

// Actor says who made a change in the audit log.
type Actor string

const (
	ByMember   Actor = "member"
	ByCustomer Actor = "customer" // a visitor of a tenant's website
	BySystem   Actor = "system"   // the worker
)

// Principal is who makes the request: a logged-in person, with their membership once
// a tenant is chosen, or a customer or the system, which have no account and no grants.
type Principal struct {
	Actor     Actor
	AccountID string
	SessionID string
	MFA       bool // logged in with a second factor
	TenantID  string
	MemberID  string
	Grants    []Grant
}

// Can reports whether the member holds perm in the company. An empty companyID
// asks for the whole tenant, which a role limited to one company never gives.
func (p *Principal) Can(perm, companyID string) bool {
	return slices.ContainsFunc(p.Grants, func(g Grant) bool { return g.covers(companyID) && g.Has(perm) })
}

// CompaniesWith returns the companies where the member holds perm, or all = true.
func (p *Principal) CompaniesWith(perm string) (ids []string, all bool) {
	for _, g := range p.Grants {
		if g.Has(perm) {
			if g.CompanyID == nil {
				return nil, true
			}
			ids = append(ids, *g.CompanyID)
		}
	}
	return ids, false
}

// Covers reports whether the member already holds everything in grants. It stops
// people from handing out, or taking over, more access than they have.
func (p *Principal) Covers(grants []Grant) bool {
	for _, want := range grants {
		company := ""
		if want.CompanyID != nil {
			company = *want.CompanyID
		}
		hasKind := func(kinds ...RoleKind) bool {
			return slices.ContainsFunc(p.Grants, func(g Grant) bool { return g.covers(company) && slices.Contains(kinds, g.Kind) })
		}
		ok := false
		switch want.Kind {
		case Owner:
			ok = hasKind(Owner)
		case Admin:
			ok = hasKind(Owner, Admin)
		case Viewer:
			ok = hasKind(Owner, Admin, Viewer)
		case Custom:
			ok = !slices.ContainsFunc(want.Permissions, func(perm string) bool { return !p.Can(perm, company) })
		}
		if !ok {
			return false
		}
	}
	return true
}

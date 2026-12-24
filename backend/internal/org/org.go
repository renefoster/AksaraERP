// Package org manages the companies of a tenant and their branches.
package org

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"erp/internal/shared/api"
	"erp/internal/shared/crud"
)

type Company struct {
	ID string `json:"id" db:"id"`
	CompanyInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type CompanyInput struct {
	Code         string `json:"code" db:"code"`
	Name         string `json:"name" db:"name"`
	BaseCurrency string `json:"base_currency" db:"base_currency"`
	Active       bool   `json:"active" db:"active"`
}

var currency = regexp.MustCompile(`^[A-Z]{3}$`)

func (in *CompanyInput) Validate() error {
	f := api.Fields{}
	checkCodeAndName(f, &in.Code, &in.Name)
	f.Check(currency.MatchString(in.BaseCurrency), "base_currency", "must be a three-letter code such as IDR")
	return f.Err()
}

type Branch struct {
	ID        string `json:"id" db:"id"`
	CompanyID string `json:"company_id" db:"company_id"`
	BranchInput
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type BranchInput struct {
	Code   string `json:"code" db:"code"`
	Name   string `json:"name" db:"name"`
	Active bool   `json:"active" db:"active"`
}

func (in *BranchInput) Validate() error {
	f := api.Fields{}
	checkCodeAndName(f, &in.Code, &in.Name)
	return f.Err()
}

func checkCodeAndName(f api.Fields, code, name *string) {
	*code, *name = strings.ToUpper(strings.TrimSpace(*code)), strings.TrimSpace(*name)
	f.Check(*code != "" && len(*code) <= 20, "code", "must be 1 to 20 characters")
	f.Check(*name != "" && len(*name) <= 200, "name", "must be 1 to 200 characters")
}

func Register(r *api.Router) {
	companies := &crud.Store[Company, CompanyInput, *CompanyInput]{
		Entity: "company", Table: "companies", Order: "code", Search: []string{"code", "name"}, Filters: []string{"active"},
		Defaults: CompanyInput{BaseCurrency: "IDR", Active: true},
		OnUpdate: func(_ *api.Ctx, old, new CompanyInput) error {
			f := api.Fields{}
			f.Check(old.BaseCurrency == new.BaseCurrency, "base_currency", "cannot change after the company is created")
			return f.Err()
		},
	}
	// Not companies.Register: the company itself is the scope, so the id is {company}.
	const path = "/v1/companies"
	r.Handle(api.Route{Method: "GET", Path: path, Permission: "company.read", Scope: api.AnyCompany,
		Do: func(c *api.Ctx) (any, error) {
			if ids, all := c.User.CompaniesWith("company.read"); !all {
				return companies.List(c, crud.Cond{SQL: "id = ANY(?::uuid[])", Arg: ids})
			}
			return companies.List(c)
		}})
	r.Handle(api.Route{Method: "POST", Path: path, Permission: "company.create", Status: http.StatusCreated,
		Do: func(c *api.Ctx) (any, error) { return companies.CreateFromBody(c) }})
	r.Handle(api.Route{Method: "GET", Path: path + "/{company}", Permission: "company.read", Scope: api.Company,
		Do: func(c *api.Ctx) (any, error) { return companies.Get(c, c.CompanyID) }})
	r.Handle(api.Route{Method: "PATCH", Path: path + "/{company}", Permission: "company.update", Scope: api.Company, WhenInactive: true,
		Do: func(c *api.Ctx) (any, error) { return companies.UpdateFromBody(c, c.CompanyID) }})
	r.Handle(api.Route{Method: "DELETE", Path: path + "/{company}", Permission: "company.delete", Scope: api.Company, WhenInactive: true,
		Do: func(c *api.Ctx) (any, error) { return nil, companies.Delete(c, c.CompanyID) }})

	branches := &crud.Store[Branch, BranchInput, *BranchInput]{
		Entity: "branch", Table: "branches", Order: "code", Search: []string{"code", "name"}, Filters: []string{"active"},
		Defaults: BranchInput{Active: true},
	}
	branches.Register(r, path+"/{company}/branches", api.Route{Scope: api.Company})
}

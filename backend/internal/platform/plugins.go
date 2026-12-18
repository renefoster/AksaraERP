package platform

import (
	"slices"

	"github.com/jackc/pgx/v5"

	"erp/internal/shared/api"
)

// Plugin describes an optional module. Everything it registers works only in companies
// that have it switched on.
type Plugin struct {
	Key      string
	Name     string
	Requires []string // plugins that must be on in the same company
	Standard bool     // part of the standard product: a new tenant has it, switched on in its first company
	Register func(*api.Router)
}

type pluginState struct {
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	Requires  []string `json:"requires"`
	Available bool     `json:"available"` // bought by the tenant
	Enabled   bool     `json:"enabled"`   // switched on in this company
}

func pluginStates(c *api.Ctx, catalogue []Plugin) ([]pluginState, error) {
	available, err := pluginKeys(c, `SELECT plugin FROM tenant_plugins`)
	if err != nil {
		return nil, err
	}
	enabled, err := pluginKeys(c, `SELECT plugin FROM company_plugins WHERE company_id = $1`, c.CompanyID)
	if err != nil {
		return nil, err
	}
	out := make([]pluginState, len(catalogue))
	for i, p := range catalogue {
		out[i] = pluginState{p.Key, p.Name, append([]string{}, p.Requires...),
			slices.Contains(available, p.Key), slices.Contains(enabled, p.Key)}
	}
	return out, nil
}

func pluginKeys(c *api.Ctx, sql string, args ...any) ([]string, error) {
	rows, err := c.Tx.Query(c, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// setPlugin switches a plugin on or off. Switching off keeps the plugin's data.
func setPlugin(catalogue []Plugin, on bool) func(*api.Ctx) (any, error) {
	return func(c *api.Ctx) (any, error) {
		if err := c.LockTenant(); err != nil {
			return nil, err
		}
		states, err := pluginStates(c, catalogue)
		if err != nil {
			return nil, err
		}
		key := c.Request.PathValue("plugin")
		i := slices.IndexFunc(states, func(s pluginState) bool { return s.Key == key })
		if i < 0 {
			return nil, api.NotFound()
		}
		if states[i].Enabled == on {
			return states[i], nil
		}
		action, sql := "disable", `DELETE FROM company_plugins WHERE tenant_id = $1 AND company_id = $2 AND plugin = $3`
		if on {
			action, sql = "enable", `INSERT INTO company_plugins (tenant_id, company_id, plugin) VALUES ($1, $2, $3)`
			if !states[i].Available {
				return nil, api.Forbidden("this plugin is not part of your subscription")
			}
		}
		for _, other := range states {
			if on && slices.Contains(states[i].Requires, other.Key) && !other.Enabled {
				return nil, api.Conflict("plugin_required", "switch on the plugin "+other.Key+" first")
			}
			if !on && other.Enabled && slices.Contains(other.Requires, key) {
				return nil, api.Conflict("plugin_required", "the plugin "+other.Key+" still needs this one")
			}
		}
		if _, err := c.Tx.Exec(c, sql, c.User.TenantID, c.CompanyID, key); err != nil {
			return nil, err
		}
		states[i].Enabled = on
		return states[i], c.Audit(action, "plugin", key, nil, nil)
	}
}

// registerPlugins panics on a broken catalogue, so a mistake stops the server at startup.
func registerPlugins(r *api.Router, catalogue []Plugin) {
	for i, p := range catalogue {
		for _, need := range p.Requires {
			if !slices.ContainsFunc(catalogue[:i], func(q Plugin) bool { return q.Key == need }) {
				panic("plugin " + p.Key + " needs " + need + ", which must come earlier in the catalogue")
			}
		}
		p.Register(r.ForPlugin(p.Key))
	}
	const path = "/v1/companies/{company}/plugins"
	r.Handle(api.Route{Method: "GET", Path: path, Permission: "plugin.read", Scope: api.Company,
		Do: func(c *api.Ctx) (any, error) {
			states, err := pluginStates(c, catalogue)
			return map[string]any{"data": states}, err
		}})
	r.Handle(api.Route{Method: "PUT", Path: path + "/{plugin}", Permission: "plugin.manage", Scope: api.Company, Do: setPlugin(catalogue, true)})
	r.Handle(api.Route{Method: "DELETE", Path: path + "/{plugin}", Permission: "plugin.manage", Scope: api.Company, Do: setPlugin(catalogue, false)})
}

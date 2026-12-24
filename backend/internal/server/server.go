// Package server assembles the modules into one API.
package server

import (
	"net/http"

	"erp/internal/employee"
	"erp/internal/org"
	"erp/internal/platform"
	"erp/internal/plugins/accounting"
	"erp/internal/plugins/employees"
	"erp/internal/shared/api"
)

// Plugins lists the optional modules; a plugin comes after the ones it requires.
var Plugins = []platform.Plugin{accounting.Plugin, employees.Plugin}

func New(config platform.Config) *api.Router {
	r := api.NewRouter(config.Pool, platform.Identity, api.NewLimiter(config.SitePerMin, config.ClientIPHeader))
	r.Public("GET /healthz", func(req *http.Request) (any, error) {
		if err := config.Pool.Ping(req.Context()); err != nil {
			return nil, &api.Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "database unavailable"}
		}
		return map[string]string{"status": "ok"}, nil
	})
	platform.Register(r, config)
	org.Register(r)
	employee.Register(r)
	return r
}

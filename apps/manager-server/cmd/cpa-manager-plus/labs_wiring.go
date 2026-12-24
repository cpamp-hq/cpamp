package main

import (
	"database/sql"
	"net/http"

	labscontroller "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/controller/labs"
	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

func newSharedLabsWiring(db *sql.DB, registry *labssvc.Registry) (*labssvc.Service, *labscontroller.Handler) {
	if db == nil {
		return nil, nil
	}
	if registry == nil {
		registry = labssvc.DefaultRegistry()
	}
	svc := labssvc.New(labsrepo.New(db), registry)
	return svc, labscontroller.New(svc)
}

func (a *freshApplication) initLabsWiring(db *sql.DB) {
	if a == nil {
		return
	}
	a.labs, a.labsHandler = newSharedLabsWiring(db, labssvc.DefaultRegistry())
}

func (a *freshApplication) setLabsRegistry(registry *labssvc.Registry) {
	if a == nil {
		return
	}
	a.labs, a.labsHandler = newSharedLabsWiring(a.usageDB, registry)
}

func (a *freshApplication) serveLabs(w http.ResponseWriter, r *http.Request, resource string) {
	w.Header().Set("Cache-Control", "no-store")
	if a == nil || a.labsHandler == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	a.labsHandler.ServeResource(w, r, resource)
}

func (u *upgradeCanonicalServer) initLabsWiring() {
	if u == nil || u.db == nil {
		return
	}
	u.labs, u.labsHandler = newSharedLabsWiring(u.db.SQLDB(), labssvc.DefaultRegistry())
}

func (u *upgradeCanonicalServer) setLabsRegistry(registry *labssvc.Registry) {
	if u == nil || u.db == nil {
		return
	}
	u.labs, u.labsHandler = newSharedLabsWiring(u.db.SQLDB(), registry)
}

func (u *upgradeCanonicalServer) serveLabs(w http.ResponseWriter, r *http.Request, resource string) {
	w.Header().Set("Cache-Control", "no-store")
	if u == nil || u.labsHandler == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	u.labsHandler.ServeResource(w, r, resource)
}

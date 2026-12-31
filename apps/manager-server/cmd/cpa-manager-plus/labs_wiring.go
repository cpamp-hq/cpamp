package main

import (
	"database/sql"
	"net/http"

	labscontroller "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/http/controller/labs"
	labsrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/labs"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/security"
	labssvc "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/labs"
)

func newSharedLabsWiring(db *sql.DB, registry *labssvc.Registry, protector *security.Protector) (*labssvc.Service, *labscontroller.Handler) {
	if db == nil {
		return nil, nil
	}
	if registry == nil {
		registry = labssvc.DefaultRegistry()
	}
	svc := labssvc.New(labsrepo.New(db), registry)
	handler := labscontroller.New(svc)
	if svc.HasFeature(labssvc.ProxyDirectoryFeatureID) {
		directory := labssvc.NewProxyDirectory(labsrepo.NewProxyDirectory(db), protector)
		if err := handler.RegisterProxyDirectory(directory); err != nil {
			panic(err) // Static registration: the feature is known and the handler is new.
		}
	}
	return svc, handler
}

func (a *freshApplication) initLabsWiring(db *sql.DB) {
	if a == nil {
		return
	}
	a.labs, a.labsHandler = newSharedLabsWiring(db, labssvc.DefaultRegistry(), a.protector)
}

func (a *freshApplication) setLabsRegistry(registry *labssvc.Registry) {
	if a == nil {
		return
	}
	a.labs, a.labsHandler = newSharedLabsWiring(a.usageDB, registry, a.protector)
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
	u.labs, u.labsHandler = newSharedLabsWiring(u.db.SQLDB(), labssvc.DefaultRegistry(), u.protector)
}

func (u *upgradeCanonicalServer) setLabsRegistry(registry *labssvc.Registry) {
	if u == nil || u.db == nil {
		return
	}
	u.labs, u.labsHandler = newSharedLabsWiring(u.db.SQLDB(), registry, u.protector)
}

func (u *upgradeCanonicalServer) serveLabs(w http.ResponseWriter, r *http.Request, resource string) {
	w.Header().Set("Cache-Control", "no-store")
	if u == nil || u.labsHandler == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	u.labsHandler.ServeResource(w, r, resource)
}

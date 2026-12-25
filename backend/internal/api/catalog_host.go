package api

import (
	"net/http"

	"k8s.io/client-go/rest"

	"github.com/f1nn17/vinaire/backend/internal/api/catalog"
)

// Marketplace are the handlers of the application routes (internal/api/catalog). Call it once the Handler is configured.
func (h *Handler) Marketplace() *catalog.Handler {
	return catalog.New(catalogHost{areaHost{h}}, catalog.Config{Catalog: h.Catalog, Releases: h.Releases, Jobs: h.InstallJobs})
}

// catalogHost is this package as internal/api/catalog sees it.
type catalogHost struct{ areaHost }

func (a catalogHost) RESTConfig(w http.ResponseWriter, r *http.Request) (*rest.Config, bool) {
	_, cfg, ok := a.h.resolveRESTConfig(w, r)
	return cfg, ok
}

func (catalogHost) Owner(r *http.Request) string { return ownerKey(r) }

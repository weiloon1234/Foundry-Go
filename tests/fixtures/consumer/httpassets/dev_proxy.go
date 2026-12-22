package httpassets

import (
	stdhttp "net/http"
	"path"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// doc-example:begin dev-proxy-fallback
// AdminDevelopment proxies the admin portal to its Vite server. The portal owns
// its prefix, its API exclusion and which requests are documents.
func AdminDevelopment(port uint16, runtimeData foundryhttp.SPARuntime) (foundryhttp.Fallback, error) {
	admin, err := foundryhttp.ParsePathPrefix("/admin")
	if err != nil {
		return foundryhttp.Fallback{}, err
	}
	api, err := foundryhttp.ParsePathPrefix("/admin/api")
	if err != nil {
		return foundryhttp.Fallback{}, err
	}
	config := foundryhttp.DefaultFallbackConfig()
	config.Exclude = []foundryhttp.PathPrefix{api}
	navigation := func(r *stdhttp.Request) bool {
		extension := path.Ext(r.URL.Path)
		return extension == "" || extension == ".html"
	}
	return foundryhttp.DevProxyFallback("web.admin.dev", admin, port, runtimeData, navigation, config)
}

// doc-example:end dev-proxy-fallback

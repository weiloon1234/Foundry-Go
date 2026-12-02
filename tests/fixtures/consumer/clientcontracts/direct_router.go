package clientcontracts

import stdhttp "net/http"

// doc-example:begin bounded-direct-router
// serveDirect accepts a caller-constructed request before it reaches the router
// or an ApplyMiddleware handler. Account for every stored representation of the
// target, since synthetic requests can supply inconsistent ones.
func serveDirect(next stdhttp.Handler, w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if !fitsDirectIngress(r) {
		w.WriteHeader(stdhttp.StatusRequestHeaderFieldsTooLarge)
		return
	}
	next.ServeHTTP(w, r)
}

func fitsDirectIngress(r *stdhttp.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	remaining := 32 << 10
	charge := func(text string) bool {
		// Charge a separator even for an empty header field or value.
		if len(text) >= remaining {
			return false
		}
		remaining -= len(text) + 1
		return true
	}
	u := r.URL
	for _, text := range []string{r.Method, r.Host, r.Proto, r.RequestURI, r.RemoteAddr,
		u.Scheme, u.Opaque, u.Host, u.Path, u.RawPath, u.RawQuery, u.Fragment, u.RawFragment} {
		if !charge(text) {
			return false
		}
	}
	if u.User != nil {
		password, _ := u.User.Password()
		if !charge(u.User.Username()) || !charge(password) {
			return false
		}
	}
	for _, fields := range []stdhttp.Header{r.Header, r.Trailer} {
		for name, values := range fields {
			if !charge(name) {
				return false
			}
			for _, value := range values {
				if !charge(value) {
					return false
				}
			}
		}
	}
	for _, coding := range r.TransferEncoding {
		if !charge(coding) {
			return false
		}
	}
	return true
}

// doc-example:end bounded-direct-router

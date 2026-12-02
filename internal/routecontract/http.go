package routecontract

// HTTPError selects the generated error presentation helper for a concrete DTO.
const HTTPError = "error"

func ValidHTTP(mode string) bool {
	return mode == "body" || mode == "response" || mode == "both" || mode == HTTPError
}

// DefaultHTTP is the single transport-helper policy used by generation and migration.
func DefaultHTTP(_ string) string { return "none" }

func HasBody(mode string) bool     { return mode == "body" || mode == "both" }
func HasResponse(mode string) bool { return mode == "response" || mode == "both" }

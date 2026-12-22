package http

import "context"

// NewJSONBenchmarkRouter serves BenchmarkTypedJSONEndpoint's declarations to
// the external allocation tests.
func NewJSONBenchmarkRouter(items []BenchmarkListItem) (*Router, error) {
	route := DefineRoute(RouteSpec{ID: "bench.items", Method: POST, Access: Public}, StaticPath("/items"))
	endpoint := DefineEndpoint(route, EmptyQuery(), JSONBody(benchmarkBodyJSON()), JSONResponse(200, benchmarkReplyJSON()))
	return NewRouter(endpoint.Handle(func(_ context.Context, in Input[NoPath, NoQuery, BenchmarkCreateBody]) (BenchmarkListReply, error) {
		return BenchmarkListReply{Items: items, Total: in.Body.Count}, nil
	}))
}

package redis

// installVariant gives a backend a program whose header comment carries the
// token, so its digest is new and its first call meets NOSCRIPT without
// touching the production path (the embedded script is still referenced only
// by newWebSocketProgram). It returns the program it installed.
//
// why: each run adds a script text to the server's script cache; a shared server may evict other
// texts (a spurious rotation for their namespaces), so the suite is not run against a production server.
func installVariant(b *WebSocketBackend, base string, history bool, token string) websocketProgram {
	b.mu.Lock()
	defer b.mu.Unlock()
	program := newWebSocketProgram(base, history, token)
	b.programs[websocketProgramKey{base, history}] = program
	return program
}

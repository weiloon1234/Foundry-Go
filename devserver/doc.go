// Package devserver implements a development server supervision loop that watches
// Go sources and declared configuration inputs, settles file change bursts,
// rebuilds the application binary without debug information, and gracefully
// restarts the child process while keeping the previous server running on build
// failure. On Unix, remaining process-group descendants are terminated whenever
// their child leader exits, including successful and failed exits.
package devserver

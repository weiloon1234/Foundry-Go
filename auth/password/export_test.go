package password

// RecordDerivations calls record with the cost of every Argon2id derivation of h.
func RecordDerivations(h *Hasher, record func(Parameters)) {
	derive := h.argon2id
	h.argon2id = func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
		record(Parameters{MemoryKiB: memory, Iterations: time, Parallelism: threads})
		return derive(password, salt, time, memory, threads, keyLen)
	}
}

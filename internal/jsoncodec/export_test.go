package jsoncodec

// OwnTypeCount lets the external test notice an entry without an example.
func OwnTypeCount() int { return len(ownTypes) }

package postgres

// Unavailable exposes unavailable to the external tests.
func Unavailable(err error) bool { return unavailable(err) }

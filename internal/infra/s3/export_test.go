package s3

// Wrap exposes wrap to the external tests.
func Wrap(format, key string, err error) error { return wrap(format, key, err) }

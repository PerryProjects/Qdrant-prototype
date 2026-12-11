package crawl

// Mask masks v as a Source that was opened with names would.
func Mask(names []string, v string) string { return (&Source{names: namePattern(names)}).mask(v) }

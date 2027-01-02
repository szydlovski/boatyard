package spec

import "regexp"

var reference = regexp.MustCompile(`^\$\{\{\s*[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)+\s*\}\}$`)

// IsReference says whether v is one reference, such as ${{db.url}}, and
// nothing else.
func IsReference(v string) bool { return reference.MatchString(v) }

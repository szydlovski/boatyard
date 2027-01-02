package spec

import (
	"slices"
	"strings"
)

// RefFields lists the references other services in the same environment
// can use to reach this one, e.g. ${{db.url}} or ${{files.accessKeyId}},
// so nobody has to guess field names.
func (s *Service) RefFields(name string) []string {
	r := func(fields ...string) []string {
		out := make([]string, 0, len(fields))
		for _, f := range fields {
			out = append(out, "${{"+name+"."+f+"}}")
		}
		return out
	}
	switch {
	case s == nil:
		return nil
	case s.Kind == KindBucket:
		return r("endpoint", "bucket", "accessKeyId", "secretAccessKey", "region", "host", "port", "publicEndpoint", "publicUrl")
	case s.Kind == KindDatabase && s.Database != nil:
		if !s.Database.HasDatabases() {
			return r("url", "password", "host", "port")
		}
		out := r("url", "user", "password", "name", "host", "port")
		for _, d := range s.Database.Databases {
			out = append(out, "${{"+name+"."+d.Name+".url}}", "${{"+name+"."+d.Name+".user}}", "${{"+name+"."+d.Name+".password}}")
		}
		return out
	}
	return r("host", "url")
}

// refAliases are other names for the fields of RefFields: what similar
// platforms call them.
var refAliases = map[string][]string{
	"url":             {"DATABASE_URL", "REDIS_URL", "MYSQL_URL", "MONGO_URL"},
	"name":            {"database"},
	"endpoint":        {"S3_ENDPOINT", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3"},
	"bucket":          {"name", "S3_BUCKET", "BUCKET"},
	"accessKeyId":     {"accessKey", "AWS_ACCESS_KEY_ID", "S3_ACCESS_KEY_ID"},
	"secretAccessKey": {"secretKey", "AWS_SECRET_ACCESS_KEY", "S3_SECRET_ACCESS_KEY"},
	"region":          {"AWS_REGION", "AWS_DEFAULT_REGION", "S3_REGION"},
	"publicUrl":       {"url"},
}

// HasRef reports whether ${{name.field}} leads to something of this
// service. An address it has no domain for counts as not there.
func (s *Service) HasRef(field string) bool {
	switch {
	case s.Kind == KindBucket && (field == "publicUrl" || field == "url"):
		return s.servesPort(BucketWebPort)
	case s.Kind == KindBucket && field == "publicEndpoint":
		return s.servesPort(BucketAPIPort)
	case field == "url" && s.Kind != KindDatabase && s.Kind != KindStatic:
		return len(s.Served()) > 0 || len(s.TailscaleDomains()) > 0 || s.PrivateAddress() != nil
	}
	extra, last := "", field
	if i := strings.LastIndex(field, "."); i >= 0 {
		extra, last = field[:i], field[i+1:]
		if s.Kind != KindDatabase || s.Database == nil || !s.Database.HasDatabases() {
			return false
		}
		if !slices.ContainsFunc(s.Database.Databases, func(d Database) bool { return d.Name == extra }) {
			return false
		}
	}
	for _, f := range s.RefFields("x") {
		f = strings.TrimSuffix(strings.TrimPrefix(f, "${{x."), "}}")
		if !strings.Contains(f, ".") && (f == last || slices.Contains(refAliases[f], last)) {
			return true
		}
	}
	return false
}

func (s *Service) servesPort(port int) bool {
	return slices.ContainsFunc(s.Served(), func(d Domain) bool { return d.Port == port }) ||
		slices.ContainsFunc(s.TailscaleDomains(), func(d PrivateDomain) bool { return d.Port == port })
}

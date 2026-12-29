package backup

import (
	"slices"
	"strings"
)

// Which parts of a service a policy covers.

// Resolve names what a policy with All backs up of a service that has have.
func (p Policy) Resolve(have Backupable) Policy {
	if !p.All {
		return p
	}
	p.Databases, p.Volumes, p.Bucket = []string{}, []string{}, have.Bucket
	for _, db := range have.Databases {
		if !slices.Contains(p.SkipDatabases, db) {
			p.Databases = append(p.Databases, db)
		}
	}
	if have.Bucket {
		return p // its files are read whole; a copy of its volume may not be
	}
	for _, v := range have.VolumeNames() {
		if !slices.Contains(p.SkipVolumes, v) {
			p.Volumes = append(p.Volumes, v)
		}
	}
	return p
}

// Uncovered lists the databases and volumes of a service that p neither
// backs up nor leaves out on purpose.
func (p Policy) Uncovered(have Backupable) (databases, volumes []string) {
	if p.All || p.NotNeeded {
		return nil, nil
	}
	for _, db := range have.Databases {
		if !slices.Contains(p.Databases, db) && !slices.Contains(p.SkipDatabases, db) {
			databases = append(databases, db)
		}
	}
	if have.Bucket {
		return databases, nil
	}
	for _, v := range have.VolumeNames() {
		// Who picked a SQLite file in a volume knows about the volume.
		lite := slices.ContainsFunc(p.SQLite, func(f string) bool { return strings.HasPrefix(f, v+"/") })
		if !lite && !slices.Contains(p.Volumes, v) && !slices.Contains(p.SkipVolumes, v) {
			volumes = append(volumes, v)
		}
	}
	return databases, volumes
}

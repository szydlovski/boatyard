package spec

import "testing"

func TestDefaultDatabase(t *testing.T) {
	for _, c := range [][3]string{
		{EngineMySQL, "mysql", "app"}, {EngineMariaDB, "mysql", "app"}, {EngineMySQL, "shop-db", "shop_db"},
		{EngineMongo, "admin", "app"}, {EngineMongo, "mysql", "mysql"}, {EnginePostgres, "postgres", "postgres"}, {"", "db", "db"},
	} {
		s := &Service{Kind: KindDatabase, Database: &DB{Engine: c[0], Version: "8"}}
		s.Normalize(c[1])
		if s.Database.Database != c[2] {
			t.Errorf("%s %s: %s, want %s", c[0], c[1], s.Database.Database, c[2])
		}
	}
	// What a service has stays.
	s := &Service{Kind: KindDatabase, Database: &DB{Engine: EngineMySQL, Version: "8.4", Database: "mysql"}}
	if s.Normalize("mysql"); s.Database.Database != "mysql" {
		t.Errorf("renamed to %s", s.Database.Database)
	}
}

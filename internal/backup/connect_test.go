package backup

import "testing"

func TestConnConfigDropsPoolParams(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"postgres://u@localhost:5432/db?sslmode=disable&pool_max_conns=3&pool_min_conns=1",
		"host=localhost user=u dbname=db sslmode=disable pool_max_conns=3 pool_min_conns=1",
	} {
		cfg, err := connConfig(replaceDBName(dsn, "other"))
		if err != nil {
			t.Fatalf("connConfig: %v", err)
		}
		if cfg.Database != "other" {
			t.Errorf("database = %q, want other", cfg.Database)
		}
		for _, k := range []string{"pool_max_conns", "pool_min_conns"} {
			if _, ok := cfg.RuntimeParams[k]; ok {
				t.Errorf("%s would be sent to the server", k)
			}
		}
	}
}

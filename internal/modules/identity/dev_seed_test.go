package identity

import (
	"context"
	"testing"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/modules/identity/auth"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
)

func TestSeedLocalDevUsers_RejectsUnauthorizedEnvironments(t *testing.T) {
	prov, err := auth.NewLocalTestProvider("pmrg-local-test-auth", "authenticated", 15*time.Minute)
	if err != nil {
		t.Fatalf("NewLocalTestProvider: %v", err)
	}
	svc := &Service{}

	baseCfg := config.Config{
		AppEnv:            "local",
		DatabaseURL:       "postgres://pmrg_app:pw@127.0.0.1:5433/pmrg_dev?sslmode=disable",
		AuthProvider:      "local_test",
		LocalDevSeedUsers: true,
	}

	cases := []struct {
		name   string
		mutate func(*config.Config)
		prov   *auth.LocalTestProvider
	}{
		{
			name:   "disabled_by_flag",
			mutate: func(c *config.Config) { c.LocalDevSeedUsers = false },
			prov:   prov,
		},
		{
			name:   "staging_env_rejected",
			mutate: func(c *config.Config) { c.AppEnv = "staging" },
			prov:   prov,
		},
		{
			name:   "production_env_rejected",
			mutate: func(c *config.Config) { c.AppEnv = "production" },
			prov:   prov,
		},
		{
			name:   "supabase_provider_rejected",
			mutate: func(c *config.Config) { c.AuthProvider = "supabase" },
			prov:   prov,
		},
		{
			name:   "non_local_database_rejected",
			mutate: func(c *config.Config) { c.DatabaseURL = "postgres://pmrg_app:pw@db.example.com:5432/pmrg_dev" },
			prov:   prov,
		},
		{
			name:   "unexpected_database_name_rejected",
			mutate: func(c *config.Config) { c.DatabaseURL = "postgres://pmrg_app:pw@127.0.0.1:5433/pmrg_prod" },
			prov:   prov,
		},
		{
			name:   "superuser_role_rejected",
			mutate: func(c *config.Config) { c.DatabaseURL = "postgres://postgres:pw@127.0.0.1:5433/pmrg_dev" },
			prov:   prov,
		},
		{
			name:   "nil_local_provider_rejected",
			mutate: func(_ *config.Config) {},
			prov:   nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseCfg
			tc.mutate(&cfg)
			if err := SeedLocalDevUsers(context.Background(), cfg, svc, tc.prov, nil); err == nil {
				t.Fatalf("expected SeedLocalDevUsers to fail closed for %s", tc.name)
			}
		})
	}
}

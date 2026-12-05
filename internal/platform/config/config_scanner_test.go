package config

import "testing"

func TestLoadFromLookup_ProductionScannerDefaults(t *testing.T) {
	baseProd := func() map[string]string {
		env := validBaseEnv()
		env["APP_ENV"] = "production"
		env["AUTH_PROVIDER"] = "supabase"
		env["SUPABASE_URL"] = "https://proj.supabase.co"
		env["SUPABASE_ANON_KEY"] = "anon"
		env["SUPABASE_SERVICE_ROLE_KEY"] = "srv"
		env["COOKIE_SECURE"] = "true"
		env["CSRF_SECRET"] = "0123456789abcdef0123456789abcdef"
		return env
	}

	t.Run("defaults_to_pdf_guard_without_clamav_addr", func(t *testing.T) {
		cfg, err := LoadFromLookup(mapLookup(baseProd()))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.FileScanner != "pdf_guard" {
			t.Fatalf("expected default FileScanner=pdf_guard, got %q", cfg.FileScanner)
		}
	})

	t.Run("defaults_to_clamav_when_clamav_addr_set", func(t *testing.T) {
		env := baseProd()
		env["CLAMAV_ADDR"] = "clamav.internal:3310"
		cfg, err := LoadFromLookup(mapLookup(env))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.FileScanner != "clamav" || cfg.ClamAVAddr != "clamav.internal:3310" {
			t.Fatalf("unexpected scanner=%q addr=%q", cfg.FileScanner, cfg.ClamAVAddr)
		}
	})

	t.Run("local_test_scanner_rejected_in_production", func(t *testing.T) {
		env := baseProd()
		env["FILE_SCANNER"] = "local_test"
		if _, err := LoadFromLookup(mapLookup(env)); err == nil {
			t.Fatal("expected local_test file scanner to be rejected in production")
		}
	})
}

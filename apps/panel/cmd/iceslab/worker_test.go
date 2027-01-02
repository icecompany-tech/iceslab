package main

import (
	"strings"
	"testing"
)

func TestWorkerStores(t *testing.T) {
	const db = "postgres://localhost:5432/panel"
	const cache = "redis://localhost:6379/1"
	for _, role := range []string{"memberships", "geo", "scheduler", "notifications"} {
		t.Run(role, func(t *testing.T) {
			env := map[string]string{"ICESLAB_STAND_DATABASE_URL": db, "ICESLAB_STAND_REDIS_URL": cache}
			lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
			cfg, err := workerSettings(role, lookup)
			if err != nil || cfg.DatabaseURL != db || (cfg.RedisURL == cache) != (role == "scheduler") {
				t.Fatal("unexpected worker stores")
			}
			env["DATABASE_URL"] = "postgres://127.0.0.1/panel"
			if _, err := workerSettings(role, lookup); err == nil {
				t.Fatal("accepted a shared legacy database")
			}
			delete(env, "ICESLAB_STAND_DATABASE_URL")
			if _, err := workerSettings(role, lookup); err == nil {
				t.Fatal("accepted only a legacy database")
			}
			env["ICESLAB_STAND_DATABASE_URL"] = db
			delete(env, "DATABASE_URL")
			delete(env, "ICESLAB_STAND_REDIS_URL")
			if _, err := workerSettings(role, lookup); (err != nil) != (role == "scheduler") {
				t.Fatal("unexpected Redis requirement")
			}
		})
	}
}

func TestNativeCommandsFailClosed(t *testing.T) {
	// Never connect to the host's stores, even if a legacy deployment is present.
	t.Setenv("ICESLAB_STAND_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://127.0.0.1:1/legacy")
	t.Setenv("API_TS_BACKEND", "invalid")
	for _, command := range []string{
		"api", "api-stand", "api migrate", "api migrate-public", "api verify-public", "worker memberships", "worker scheduler",
		"worker geo", "worker notifications", "api-stand worker scheduler",
		"api-stand worker geo", "user-update-stand worker notifications",
	} {
		if err := run(strings.Fields(command)); err == nil || !strings.Contains(err.Error(), "ICESLAB_STAND_DATABASE_URL") {
			t.Fatalf("%s did not reject an empty native database before startup", command)
		}
	}
	for _, command := range []string{"worker", "worker unknown", "worker geo extra", "api typo", "api verify-public dir extra", "api migrate-public dir extra"} {
		if err := run(strings.Fields(command)); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("unexpected command accepted: %s", command)
		}
	}
}

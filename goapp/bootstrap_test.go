package main

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBootstrapPublicLibraries(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec("DELETE FROM libraries"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config Config
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Libraries) != 16 {
		t.Fatalf("expected 15 libraries and a pending library, got %d", len(config.Libraries))
	}
	duplicate := config
	duplicate.Libraries = append(duplicate.Libraries, config.Libraries[0])
	if err := bootstrapLibraries(db, duplicate); err == nil {
		t.Fatal("expected duplicate to abort initialization")
	}
	if err := bootstrapLibraries(db, config); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE libraries SET multiplier=1.5, yuque_slug='custom' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if err := bootstrapLibraries(db, config); err != nil {
		t.Fatal(err)
	}
	libraries, err := listLibraries(db)
	if err != nil || len(libraries) != 16 || libraries[0].Multiplier != 1.5 || libraries[0].Slug != "custom" {
		t.Fatalf("unexpected libraries on restart: %v %v", libraries, err)
	}
	for _, group := range classificationGroups {
		for _, name := range group.Members {
			if _, err := os.Stat("../profiles/" + name + ".md"); err != nil {
				t.Fatal(err)
			}
			var found bool
			if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM libraries WHERE name=?)", name).Scan(&found); err != nil || !found {
				t.Fatalf("missing library %s", name)
			}
		}
	}
}

package engine

import (
	"os"
	"strings"
	"testing"

	"unbound/engine/customlua"
)

func TestGetProfiles(t *testing.T) {
	defer SetConfigDirForTest(t.TempDir())()
	tempDir, err := os.MkdirTemp("", "unbound_profiles_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	profiles := GetProfiles(tempDir)
	if len(profiles) == 0 {
		t.Errorf("GetProfiles returned empty list")
	}

	for _, p := range profiles {
		if p.Name == "" {
			t.Errorf("Profile has empty name")
		}
		if len(p.Args) == 0 {
			t.Errorf("Profile %s has no arguments", p.Name)
		}
	}
}

func TestGetAdvancedProfiles(t *testing.T) {
	defer SetConfigDirForTest(t.TempDir())()
	tempDir, err := os.MkdirTemp("", "unbound_adv_profiles_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	advProfiles := GetAdvancedProfiles(tempDir)
	if len(advProfiles) == 0 {
		t.Errorf("GetAdvancedProfiles returned empty list")
	}

	for _, p := range advProfiles {
		if p.Name == "" {
			t.Errorf("Advanced profile has empty name")
		}
	}
}

func TestCustomScriptPersistence(t *testing.T) {
	defer SetConfigDirForTest(t.TempDir())()
	testScript := `-- Custom LUA Strategy Test
function desync_custom(ctx)
    DLOG("Custom strategy executed")
end
`

	err := SaveCustomScript(testScript)
	if err != nil {
		t.Fatalf("SaveCustomScript failed: %v", err)
	}

	loaded, err := LoadCustomScript()
	if err != nil {
		t.Fatalf("LoadCustomScript failed: %v", err)
	}

	if loaded != testScript {
		t.Errorf("Loaded custom script does not match saved script.\nExpected: %s\nGot: %s", testScript, loaded)
	}
}

func TestCustomScriptValidationPreservesLastGoodFile(t *testing.T) {
	defer SetConfigDirForTest(t.TempDir())()
	if got, err := LoadCustomScript(); err != nil || got != "" {
		t.Fatalf("new editor: %q, %v", got, err)
	}
	if _, err := customlua.LoadValidated(); err == nil {
		t.Fatal("allowed start without a script")
	}
	const good = "local split = multisplit\nfunction multisplit(ctx, desync) return split(ctx, desync) end\nerror('must not run')"
	if err := SaveCustomScript(good); err != nil {
		t.Fatal(err)
	}
	for i, invalid := range []string{"", "-- only a comment", "local x = 1\nfunction bad(", "return 1\x00", "return 1\xff", strings.Repeat(" ", 256<<10) + "return 1"} {
		if err := SaveCustomScript(invalid); err == nil {
			t.Fatalf("invalid Lua accepted at index %d", i)
		}
		if data, err := customlua.LoadValidated(); err != nil || string(data) != good {
			t.Fatalf("last valid script lost: %q, %v", data, err)
		}
	}
	path, err := customlua.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("function ("), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := customlua.LoadValidated(); err == nil || !strings.Contains(err.Error(), "строка 1") {
		t.Fatalf("expected a useful syntax error before launch: %v", err)
	}
	if got, err := LoadCustomScript(); err != nil || got != "function (" {
		t.Fatalf("cannot repair invalid Lua in editor: %q, %v", got, err)
	}
	if err := SaveCustomScript(good); err != nil {
		t.Fatal(err)
	}
}

func TestUserAgent(t *testing.T) {
	ua := UserAgent()
	if ua == "" {
		t.Errorf("UserAgent returned empty string")
	}
	if ua != "Unbound/"+Version {
		t.Errorf("UserAgent mismatch. Got %s, expected Unbound/%s", ua, Version)
	}
}

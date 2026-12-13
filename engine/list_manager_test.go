package engine

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseListSync(t *testing.T) {
	dir := t.TempDir()
	defer SetConfigDirForTest(dir)()
	const original = "# manual\r\nYouTube.com\r\n\r\nlocal.example"
	if err := SaveUserList("youtube.txt", original); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		b, err := os.ReadFile(filepath.Join(dir, "lists", "youtube.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const base = "https://raw.githubusercontent.com/bobberdolle1/unbound/v0.9.0/engine/lists/"
	client := updateClient()
	var discord string
	client.Transport = updateTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case GitHubAPIURL:
			return updateResponse(200, `{"tag_name":"v0.9.0"}`), nil
		case base + "youtube.txt":
			return updateResponse(200, "youtube.com\nyoutu.be\nYoUtU.be\n"), nil
		case base + "discord.txt":
			if discord != "404" {
				return updateResponse(200, discord), nil
			}
		default:
			t.Fatalf("unexpected source %s", req.URL)
		}
		return updateResponse(404, ""), nil
	})
	for _, discord = range []string{"404", "", "<html>", "discord.com\n--option=bad", strings.Repeat("d", 256<<10+1)} {
		if _, err := updateHostlists(t.Context(), client); err == nil || read() != original {
			t.Fatal("invalid pair changed first list")
		}
	}
	discord = "discord.com"
	for _, count := range []string{"2", "0"} {
		msg, err := updateHostlists(t.Context(), client)
		if err != nil || !strings.Contains(msg, ": "+count+".") || read() != original+"\r\nyoutu.be\r\n" {
			t.Fatalf("merge: %s %v %q", msg, err, read())
		}
	}
}

package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"unbound/engine/internal/configdir"
)

func GetListsDir() (string, error) { return configdir.GetListsDir() }

var listMu sync.Mutex

func SaveUserList(name, content string) error {
	if filepath.Base(name) != name || !filepath.IsLocal(name) {
		return errors.New("invalid list name")
	}
	dir, err := GetListsDir()
	if err != nil {
		return err
	}
	listMu.Lock()
	defer listMu.Unlock()
	return WritePrivateFile(filepath.Join(dir, name), []byte(content))
}

// Hosts are data, not command-line options, regexes, wildcards, or paths.
var listDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func UpdateHostlists(ctx context.Context) (string, error) {
	return updateHostlists(ctx, updateClient())
}

func updateHostlists(ctx context.Context, client *http.Client) (string, error) {
	tag, err := latestTag(ctx, client, GitHubAPIURL)
	if err != nil {
		return "", err
	}
	dir, err := GetListsDir()
	if err != nil {
		return "", err
	}
	type list struct {
		name    string
		domains []string
	}
	lists := []list{{name: "youtube.txt"}, {name: "discord.txt"}}
	// Never merge a failed download, HTML error page, or a partial pair.
	for i := range lists {
		l := &lists[i]
		url := "https://raw.githubusercontent.com/bobberdolle1/unbound/" + tag + "/engine/lists/" + l.name
		data, err := fetchUpdateData(ctx, client, url, 256<<10)
		if err != nil {
			return "", fmt.Errorf("%s: %w", l.name, err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			domain := strings.ToLower(strings.TrimSpace(line))
			if domain == "" || strings.HasPrefix(domain, "#") {
				continue
			}
			if len(domain) > 253 || !listDomain.MatchString(domain) {
				return "", fmt.Errorf("%s: неверный формат домена", l.name)
			}
			l.domains = append(l.domains, domain)
		}
		if len(l.domains) == 0 {
			return "", fmt.Errorf("%s: пустой список", l.name)
		}
	}
	listMu.Lock()
	defer listMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	added := 0
	for _, l := range lists {
		n, err := appendDomains(filepath.Join(dir, l.name), l.domains)
		if err != nil {
			return "", fmt.Errorf("добавлено: %d; %s: %w", added, l.name, err)
		}
		added += n
	}
	return fmt.Sprintf("YouTube и Discord · UNBOUND %s. Добавлено доменов: %d.", tag, added), nil
}

func appendDomains(path string, domains []string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	seen := make(map[string]bool, len(domains))
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		host, _, _ := strings.Cut(string(line), "#")
		seen[strings.ToLower(strings.TrimSpace(host))] = true
	}
	eol := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		eol = "\r\n"
	}
	added := 0
	for _, host := range domains {
		if seen[host] {
			continue
		}
		if len(data) != 0 && data[len(data)-1] != '\n' {
			data = append(data, eol...)
		}
		data = append(data, host...)
		data = append(data, eol...)
		seen[host] = true
		added++
	}
	if added == 0 {
		return 0, nil
	}
	return added, WritePrivateFile(path, data)
}

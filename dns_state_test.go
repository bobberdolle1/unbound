package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unbound/engine"
)

func TestDNSOwnershipRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.json")
	auto := dnsConfig{Auto: true}
	public := dnsConfig{Servers: []string{"8.8.8.8", "8.8.4.4"}}
	target := dnsConfig{Servers: engine.GetSecureDNSServers()}
	current := []dnsConfig{auto, public, target}
	writes := 0
	fail := true
	online := true
	q := dnsQuery(func() ([]dnsAdapter, error) {
		var adapters []dnsAdapter
		for i, name := range []string{"wired", "wifi", "external"} {
			if i == 1 && !online {
				continue
			}
			adapters = append(adapters, dnsAdapter{id: name, current: current[i], write: func(next dnsConfig) error {
				j, err := loadDNS(path)
				if err != nil || j == nil {
					t.Fatalf("write before journal: %v", err)
				}
				if i == 2 {
					t.Fatal("claimed pre-existing DNS")
				}
				writes++
				current[i] = next
				if i == 1 && fail && next.equal(target) {
					return errors.New("failed after write")
				}
				return nil
			}})
		}
		return adapters, nil
	})
	if err := q.change(path, false); err != nil || writes != 0 {
		t.Fatal("unowned reset")
	}
	if err := q.change(path, true); err == nil || !current[0].equal(auto) || !current[1].equal(public) || writes != 4 {
		t.Fatalf("partial apply: %v %#v %d", err, current, writes)
	}
	fail = false
	if err := q.change(path, true); err != nil {
		t.Fatal(err)
	}
	if err := q.change(path, true); err == nil {
		t.Fatal("existing ownership overwritten")
	}
	external := dnsConfig{Servers: []string{"1.1.1.1", "9.9.9.9"}}
	current[0] = external
	online = false
	if err := q.change(path, false); err == nil || !current[0].equal(external) {
		t.Fatal("offline adapter lost or changed DNS overwritten")
	}
	j, err := loadDNS(path)
	if err != nil || len(j.Changes) != 1 || j.Changes[0].ID != "wifi" {
		t.Fatalf("wrong pending restore: %+v %v", j, err)
	}
	current[0] = target
	online = true
	if err := q.change(path, false); err != nil || !current[0].equal(target) || !current[1].equal(public) {
		t.Fatalf("retry: %v %+v", err, current)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale journal")
	}
}

func TestDNSInterruptedTransactionsStayPending(t *testing.T) {
	defer engine.SetConfigDirForTest(t.TempDir())()
	path, err := dnsPath()
	if err != nil {
		t.Fatal(err)
	}
	current := dnsConfig{Auto: true}
	failRestore := true
	q := dnsQuery(func() ([]dnsAdapter, error) {
		return []dnsAdapter{{id: "eth", current: current, write: func(next dnsConfig) error {
			j, err := loadDNS(path)
			if err != nil || j == nil || j.Complete {
				t.Fatalf("write without pending journal: %+v %v", j, err)
			}
			if next.Auto && failRestore {
				return errors.New("offline")
			}
			current = next
			return nil
		}}}, nil
	})
	if err := q.change(path, true); err != nil {
		t.Fatal(err)
	}
	if j, err := loadDNS(path); err != nil || j == nil || !j.Complete {
		t.Fatalf("missing commit marker: %+v %v", j, err)
	}
	if err := q.change(path, false); err == nil {
		t.Fatal("failed restore reported success")
	}
	if j, err := loadDNS(path); err != nil || j == nil || j.Complete {
		t.Fatalf("restore lost pending state: %+v %v", j, err)
	}
	if status, err := dnsStatus(); err != nil || status != "pending" {
		t.Fatalf("interrupted restore: %s %v", status, err)
	}
	failRestore = false
	if err := q.change(path, false); err != nil || !current.Auto {
		t.Fatalf("retry failed: %+v %v", current, err)
	}
}

func TestDNSRejectsAmbiguousJournalAndUnverifiedWrites(t *testing.T) {
	temp := t.TempDir()
	path := filepath.Join(temp, "journal.json")
	writes := 0
	q := dnsQuery(func() ([]dnsAdapter, error) {
		return []dnsAdapter{{id: "eth", current: dnsConfig{Auto: true}, write: func(dnsConfig) error { writes++; return nil }}}, nil
	})
	for _, data := range []string{`{`, `{"applied":true,"adapters":[{"interface_index":5}]}`, `{"version":1,"target":{"servers":["1.1.1.1"]},"changes":[{"id":"eth","before":{"servers":["invalid"]}}]}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if q.change(path, false) == nil || q.change(path, true) == nil || writes != 0 {
			t.Fatal("invalid journal allowed changes")
		}
	}
	if err := q.change(filepath.Join(temp, "absent", "journal"), true); err == nil || writes != 0 {
		t.Fatal("failed journal write allowed network mutation")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := q.change(path, true); err == nil || writes != 1 {
		t.Fatal("successful command without effective change was accepted")
	}
}

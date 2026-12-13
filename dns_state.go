package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"unbound/engine"
)

// Auto and Servers describe configuration, not the current DHCP lease. A
// NetworkManager profile can have manual servers AND accept automatic DNS.
type dnsConfig struct {
	Servers []string `json:"servers"`
	Auto    bool     `json:"auto"`
}

func (c dnsConfig) equal(other dnsConfig) bool {
	return c.Auto == other.Auto && slices.Equal(c.Servers, other.Servers)
}
func (c dnsConfig) valid() bool {
	if !c.Auto && len(c.Servers) == 0 {
		return false
	}
	for _, s := range c.Servers {
		if ip, err := netip.ParseAddr(s); err != nil || ip.Zone() != "" {
			return false
		}
	}
	return true
}

type dnsAdapter struct {
	id      string
	current dnsConfig
	write   func(dnsConfig) error
}

type dnsChange struct {
	ID     string    `json:"id"`
	Before dnsConfig `json:"before"`
}
type dnsJournal struct {
	Version  int         `json:"version"`
	Complete bool        `json:"complete"`
	Target   dnsConfig   `json:"target"`
	Changes  []dnsChange `json:"changes"`
}

var dnsMu sync.Mutex

func dnsPath() (string, error) {
	dir, err := engine.GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "securedns_"+runtime.GOOS+"_state.json"), nil
}

func loadDNS(path string) (*dnsJournal, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var j dnsJournal
	invalid := errors.New("старый или повреждённый журнал DNS: проверьте параметры адаптеров вручную и сохраните копию файла " + filepath.Base(path) + " перед его переносом")
	if json.Unmarshal(b, &j) != nil || j.Version != 1 || !j.Target.valid() || j.Target.Auto || len(j.Changes) == 0 {
		return nil, invalid
	}
	seen := map[string]bool{}
	for _, change := range j.Changes {
		if change.ID == "" || seen[change.ID] || !change.Before.valid() || change.Before.equal(j.Target) {
			return nil, invalid
		}
		seen[change.ID] = true
	}
	return &j, nil
}

func (j *dnsJournal) save(path string) error {
	if len(j.Changes) == 0 {
		return os.Remove(path)
	}
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return engine.WritePrivateFile(path, data)
}

type dnsQuery func() ([]dnsAdapter, error)

func (q dnsQuery) lookup(id string) (dnsAdapter, error) {
	devices, err := q()
	if err != nil {
		return dnsAdapter{}, err
	}
	for _, a := range devices {
		if a.id == id {
			return a, nil
		}
	}
	return dnsAdapter{}, errors.New("адаптер недоступен: подключите его и повторите восстановление DNS")
}

func (q dnsQuery) writeVerified(a dnsAdapter, next dnsConfig) error {
	if err := a.write(next); err != nil {
		return err
	}
	check, err := q.lookup(a.id)
	if err != nil {
		return err
	}
	if !check.current.equal(next) {
		return errors.New("ОС не подтвердила настройку DNS")
	}
	return nil
}

func (q dnsQuery) restore(path string, j *dnsJournal) error {
	if j.Complete {
		j.Complete = false
		if err := j.save(path); err != nil {
			return err
		}
	}
	var pending []dnsChange
	var failures []error
	for _, change := range j.Changes {
		a, err := q.lookup(change.ID)
		// A new setting belongs to someone else. Never reassert ownership on a later retry.
		if err == nil && a.current.equal(j.Target) {
			err = q.writeVerified(a, change.Before)
		}
		if err != nil {
			pending = append(pending, change)
			failures = append(failures, err)
		}
	}
	j.Changes = pending
	return errors.Join(errors.Join(failures...), j.save(path))
}

func (q dnsQuery) change(path string, enable bool) error {
	j, err := loadDNS(path)
	if err != nil {
		return err
	}
	if !enable {
		if j == nil {
			return nil
		}
		return q.restore(path, j)
	}
	if j != nil {
		return errors.New("сначала восстановите прежние настройки DNS")
	}
	devices, err := q()
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return errors.New("нет активных физических адаптеров с поддерживаемыми параметрами DNS")
	}
	j = &dnsJournal{Version: 1, Target: dnsConfig{Servers: engine.GetSecureDNSServers()}}
	if !j.Target.valid() {
		return errors.New("некорректный целевой DNS")
	}
	seen := map[string]bool{}
	for _, a := range devices {
		if seen[a.id] || a.id == "" || !a.current.valid() {
			return errors.New("невозможно однозначно определить исходную конфигурацию DNS")
		}
		seen[a.id] = true
	}
	for _, a := range devices {
		if a.current.equal(j.Target) {
			continue
		}
		fresh, err := q.lookup(a.id)
		if err == nil && !fresh.current.equal(a.current) {
			err = errors.New("конфигурация DNS изменилась во время настройки")
		}
		if err == nil {
			// Only journal attempted changes. An interrupted write can be retried
			// safely because restore compares the complete ordered configuration.
			j.Changes = append(j.Changes, dnsChange{ID: a.id, Before: a.current})
			if err = j.save(path); err != nil {
				j.Changes = j.Changes[:len(j.Changes)-1]
			} else {
				err = q.writeVerified(fresh, j.Target)
			}
		}
		if err != nil {
			if len(j.Changes) != 0 {
				return errors.Join(err, q.restore(path, j))
			}
			return err
		}
	}
	if len(j.Changes) == 0 {
		return errors.New("этот DNS уже задан вне UNBOUND; изменять и восстанавливать его не требуется")
	}
	j.Complete = true
	if err := j.save(path); err != nil {
		j.Complete = false
		return errors.Join(err, q.restore(path, j))
	}
	return nil
}

func setSecureDNSImpl(enabled bool) error {
	dnsMu.Lock()
	defer dnsMu.Unlock()
	path, err := dnsPath()
	if err != nil {
		return err
	}
	return dnsQuery(queryDNS).change(path, enabled)
}

func dnsStatus() (string, error) {
	dnsMu.Lock()
	defer dnsMu.Unlock()
	path, err := dnsPath()
	if err != nil {
		return "", err
	}
	j, err := loadDNS(path)
	if err != nil {
		return "", err
	}
	if j == nil {
		return "unmanaged", nil
	}
	if !j.Complete {
		return "pending", nil
	}
	devices, err := queryDNS()
	if err != nil {
		return "pending", err
	}
	for _, change := range j.Changes {
		if !slices.ContainsFunc(devices, func(a dnsAdapter) bool { return a.id == change.ID && a.current.equal(j.Target) }) {
			return "pending", nil
		}
	}
	return "managed", nil
}

func dnsStatusLabel() string {
	status, err := dnsStatus()
	if err != nil {
		return fmt.Sprintf("не удалось проверить: %v", err)
	}
	switch status {
	case "managed":
		return "применён на изменённых адаптерах"
	case "pending":
		return "проверьте адаптеры и восстановите настройки"
	}
	return "не управляется UNBOUND"
}

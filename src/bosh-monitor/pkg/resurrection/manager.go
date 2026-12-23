package resurrection

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"maps"
	"sync"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"gopkg.in/yaml.v3"
)

type Manager struct {
	mu                    sync.RWMutex
	parsedRules           []Rule
	logger                *slog.Logger
	resurrectionConfigSHA []string
}

func NewManager(logger *slog.Logger) *Manager {
	return &Manager{
		logger: logger,
	}
}

func (m *Manager) ResurrectionEnabled(deploymentName, instanceGroup string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	enabled := true
	for _, rule := range m.parsedRules {
		if rule.Applies(deploymentName, instanceGroup) {
			enabled = enabled && rule.Enabled
		}
	}
	return enabled
}

func (m *Manager) UpdateRules(resurrectionConfigs []director.ResurrectionConfig) {
	if resurrectionConfigs == nil {
		return
	}

	var newSHAs []string
	for _, config := range resurrectionConfigs {
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(config.Content)))
		newSHAs = append(newSHAs, hash)
	}

	m.mu.RLock()
	unchanged := shasEqual(m.resurrectionConfigSHA, newSHAs)
	m.mu.RUnlock()
	if unchanged {
		m.logger.Info("Resurrection config remains the same")
		return
	}

	m.logger.Info("Resurrection config update starting...")

	var newRules []Rule
	for _, config := range resurrectionConfigs {
		var parsed *struct {
			Rules []interface{} `yaml:"rules"`
		}
		if err := yaml.Unmarshal([]byte(config.Content), &parsed); err != nil || parsed == nil {
			m.logger.Error("Failed to parse resurrection config, keeping the previous rules", "error", err)
			return
		}
		for _, entry := range parsed.Rules {
			ruleHash, _ := entry.(map[string]interface{})
			rule, err := ParseRule(ruleHash)
			if err != nil {
				m.logger.Error("Failed to parse resurrection config rule", "rule", entry, "error", err)
				continue
			}
			newRules = append(newRules, rule)
		}
	}

	m.mu.Lock()
	m.parsedRules = newRules
	m.resurrectionConfigSHA = newSHAs
	m.mu.Unlock()
	m.logger.Info("Resurrection config update finished")
}

type Rule struct {
	Enabled       bool
	IncludeFilter Filter
	ExcludeFilter Filter
}

func ParseRule(data map[string]interface{}) (Rule, error) {
	enabledVal, ok := data["enabled"]
	if !ok {
		return Rule{}, fmt.Errorf("required property 'enabled' was not specified in object")
	}
	enabled, ok := enabledVal.(bool)
	if !ok {
		return Rule{}, fmt.Errorf("property 'enabled' value (%v) did not match the required type 'Boolean'", enabledVal)
	}

	include, err := ParseFilter(data, "include", FilterTypeInclude)
	if err != nil {
		return Rule{}, err
	}
	exclude, err := ParseFilter(data, "exclude", FilterTypeExclude)
	if err != nil {
		return Rule{}, err
	}

	return Rule{
		Enabled:       enabled,
		IncludeFilter: include,
		ExcludeFilter: exclude,
	}, nil
}

func (r Rule) Applies(deploymentName, instanceGroup string) bool {
	return r.IncludeFilter.Applies(deploymentName, instanceGroup) &&
		!r.ExcludeFilter.Applies(deploymentName, instanceGroup)
}

type FilterType int

const (
	FilterTypeInclude FilterType = iota
	FilterTypeExclude
)

type Filter struct {
	DeploymentNames []string
	InstanceGroups  []string
	Type            FilterType
}

func ParseFilter(rule map[string]interface{}, key string, filterType FilterType) (Filter, error) {
	f := Filter{Type: filterType}
	value, ok := rule[key]
	if !ok {
		return f, nil
	}
	data, ok := value.(map[string]interface{})
	if !ok {
		return f, fmt.Errorf("property '%s' value (%v) did not match the required type 'Hash'", key, value)
	}
	for name, dst := range map[string]*[]string{"deployments": &f.DeploymentNames, "instance_groups": &f.InstanceGroups} {
		switch list := data[name].(type) {
		case nil:
		case []interface{}:
			for _, v := range list {
				*dst = append(*dst, fmt.Sprintf("%v", v))
			}
		default:
			return f, fmt.Errorf("property '%s.%s' value (%v) did not match the required type 'Array'", key, name, list)
		}
	}
	return f, nil
}

func (f Filter) Applies(deploymentName, instanceGroup string) bool {
	if f.hasInstanceGroups() && !contains(f.InstanceGroups, instanceGroup) {
		return false
	}
	if f.hasDeployments() && !contains(f.DeploymentNames, deploymentName) {
		return false
	}
	if f.Type == FilterTypeInclude {
		return true
	}
	return f.hasAnyFilter()
}

func (f Filter) hasDeployments() bool {
	return len(f.DeploymentNames) > 0
}

func (f Filter) hasInstanceGroups() bool {
	return len(f.InstanceGroups) > 0
}

func (f Filter) hasAnyFilter() bool {
	return f.hasDeployments() || f.hasInstanceGroups()
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

func shasEqual(a, b []string) bool {
	aSet := make(map[string]bool, len(a))
	for _, s := range a {
		aSet[s] = true
	}
	bSet := make(map[string]bool, len(b))
	for _, s := range b {
		bSet[s] = true
	}
	return maps.Equal(aSet, bSet)
}

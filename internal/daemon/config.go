package daemon

import (
	"slices"
	"strings"

	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/logging"
	"github.com/icinga/icinga-go-library/notifications/source"
	"github.com/icinga/icinga-kubernetes/internal/metrics"
	"github.com/icinga/icinga-kubernetes/internal/sync"
	"github.com/pkg/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
)

// DefaultConfigPath specifies the default location of Icinga for Kubernetes's
// config.yml if not set via command line flag.
const DefaultConfigPath = "./config.yml"

// Config defines Icinga for Kubernetes config.
type Config struct {
	Database      database.Config          `yaml:"database" envPrefix:"DATABASE_"`
	Logging       LoggingConfig            `yaml:"logging" envPrefix:"LOGGING_"`
	Notifications source.Config            `yaml:"notifications" envPrefix:"NOTIFICATIONS_"`
	Prometheus    metrics.PrometheusConfig `yaml:"prometheus" envPrefix:"PROMETHEUS_"`
	Namespaces    NamespacesConfig         `yaml:"namespaces" envPrefix:"NAMESPACES_"`
	RateLimit     RateLimitConfig          `yaml:"rate_limit" envPrefix:"RATE_LIMIT_"`
	ContainerLogs sync.ContainerLogsConfig `yaml:"container_logs" envPrefix:"CONTAINER_LOGS_"`
}

// RateLimitConfig configures the client-side rate limit of the Kubernetes API client,
// a token bucket shared by all requests to the Kubernetes API.
type RateLimitConfig struct {
	// QPS is the sustained number of requests per second. A negative value
	// disables the rate limit.
	QPS float32 `yaml:"qps" env:"QPS" default:"5"`
	// How many requests may be sent at once before being throttled to QPS.
	// Ignored if QPS is negative.
	Burst int `yaml:"burst" env:"BURST" default:"10"`
}

// Validate returns an error if QPS is 0 or Burst is not positive.
func (c *RateLimitConfig) Validate() error {
	// client-go would silently replace 0 with its default.
	if c.QPS == 0 {
		return errors.New("rate_limit.qps must not be 0, set a negative value to disable the rate limit")
	}

	if c.Burst <= 0 {
		return errors.New("rate_limit.burst must be greater than 0")
	}

	return nil
}

// NamespacesConfig selects the namespaces to synchronize, either the Include
// ones or all but the Exclude ones. If both are empty, all namespaces are
// synchronized.
type NamespacesConfig struct {
	Include []string `yaml:"include" env:"INCLUDE"`
	Exclude []string `yaml:"exclude" env:"EXCLUDE"`
}

// Validate returns an error if both Include and Exclude are set, or if they
// contain an invalid or duplicate namespace name.
func (c *NamespacesConfig) Validate() error {
	if len(c.Exclude) > 0 && len(c.Include) > 0 {
		return errors.New("exclude and include cannot be set at the same time")
	}

	for _, namespace := range slices.Concat(c.Include, c.Exclude) {
		if errs := apivalidation.ValidateNamespaceName(namespace, false); len(errs) > 0 {
			return errors.Errorf("invalid namespace %q: %s", namespace, strings.Join(errs, ", "))
		}
	}

	var found []string
	for _, namespace := range c.Include {
		if slices.Contains(found, namespace) {
			return errors.Errorf("namespace %q cannot be included twice", namespace)
		}
		found = append(found, namespace)
	}

	for _, namespace := range c.Exclude {
		if slices.Contains(found, namespace) {
			return errors.Errorf("namespace %q cannot be excluded twice", namespace)
		}
		found = append(found, namespace)
	}

	return nil
}

// Validate checks constraints in the supplied configuration and returns
// an error if they are violated.
func (c *Config) Validate() error {
	if err := c.Database.Validate(); err != nil {
		return err
	}

	if err := c.Logging.Validate(); err != nil {
		return err
	}

	if err := c.Prometheus.Validate(); err != nil {
		return err
	}

	if err := c.Namespaces.Validate(); err != nil {
		return err
	}

	if err := c.RateLimit.Validate(); err != nil {
		return err
	}

	if err := c.ContainerLogs.Validate(); err != nil {
		return err
	}

	return c.Notifications.Validate()
}

// ConfigFlagGlue provides a glue struct for the CLI config flag.
//
// ConfigFlagGlue implements the [github.com/icinga/icinga-go-library/config.Flags] interface.
type ConfigFlagGlue struct {
	// Config is the path to the config file
	Config string
}

// GetConfigPath retrieves the path to the configuration file. It returns the
// path specified via the command line, or DefaultConfigPath if none is provided.
func (f ConfigFlagGlue) GetConfigPath() string {
	if f.Config == "" {
		return DefaultConfigPath
	}

	return f.Config
}

// IsExplicitConfigPath indicates whether the configuration file path was explicitly set.
func (f ConfigFlagGlue) IsExplicitConfigPath() bool {
	return f.Config != ""
}

// LoggingConfig extends the icinga-go-library logging configuration with the
// verbosity of the Kubernetes client libraries.
type LoggingConfig struct {
	logging.Config `yaml:",inline"`

	// Kubernetes is the klog verbosity of the Kubernetes client libraries, from 0 to 9.
	// It does not affect the log output of Icinga for Kubernetes itself,
	// and the -v/--v command line flag takes precedence over it.
	Kubernetes int32 `yaml:"kubernetes" env:"KUBERNETES" default:"0"`
}

// Validate checks constraints in the supplied logging configuration and returns an error if they are violated.
func (c *LoggingConfig) Validate() error {
	if c.Kubernetes < 0 || c.Kubernetes > 9 {
		return errors.New("logging.kubernetes must be between 0 and 9")
	}

	return c.Config.Validate()
}

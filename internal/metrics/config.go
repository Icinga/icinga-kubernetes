package metrics

import (
	"crypto/tls"
	"strings"

	"github.com/icinga/icinga-go-library/config"
	"github.com/pkg/errors"
)

// PrometheusConfig defines Prometheus configuration.
type PrometheusConfig struct {
	Url        string    `yaml:"url" env:"URL"`
	TlsOptions tlsConfig `yaml:",inline"`
	Username   string    `yaml:"username" env:"USERNAME"`
	Password   string    `yaml:"password" env:"PASSWORD"`
	Token      string    `yaml:"token" env:"TOKEN"`
	TokenFile  string    `yaml:"token_file" env:"TOKEN_FILE"`
}

// Validate checks constraints in the supplied Prometheus configuration and
// returns an error if they are violated.
func (c *PrometheusConfig) Validate() error {
	// Values loaded later from the database or by auto-detection never clear
	// local ones, so conflicting local authentication options stay conflicting
	// even without a local URL.
	if c.Username != "" && (c.Token != "" || c.TokenFile != "") {
		return errors.New("username/password and token authentication are mutually exclusive")
	}

	if c.Token != "" && c.TokenFile != "" {
		return errors.New("token and token_file are mutually exclusive")
	}

	if c.Token != "" && strings.TrimSpace(c.Token) == "" {
		return errors.New("token must not be blank")
	}

	if c.Url != "" {
		tlsOn := c.TlsOptions.Enable != nil && *c.TlsOptions.Enable
		if !tlsOn && (c.TlsOptions.Ca != "" || c.TlsOptions.Cert != "" || c.TlsOptions.Key != "") {
			return errors.New("ca, cert and key require tls to be enabled")
		}
		if tlsOn && !strings.HasPrefix(strings.ToLower(c.Url), "https://") {
			return errors.New("tls requires an https:// url")
		}

		if (c.TlsOptions.Cert == "") != (c.TlsOptions.Key == "") {
			return errors.New("both cert and key must be provided")
		}

		if (c.Username == "") != (c.Password == "") {
			return errors.New("both username and password must be provided")
		}
	}

	return nil
}

// tlsConfig defines the TLS options of the Prometheus client.
//
// It mirrors config.TLS instead of embedding it, because Enable and Insecure
// must be pointers so that an option that is not set locally can be told apart
// from false when syncing the configuration to the database.
type tlsConfig struct {
	Enable   *bool  `yaml:"tls" env:"TLS"`
	Insecure *bool  `yaml:"insecure" env:"INSECURE"`
	Cert     string `yaml:"cert" env:"CERT"`
	Key      string `yaml:"key" env:"KEY,unset"`
	Ca       string `yaml:"ca" env:"CA"`
}

// MakeConfig assembles a *tls.Config from the TLS options using
// [config.TLS.MakeConfig], treating unset Enable and Insecure as false.
// It returns nil without an error if TLS is not enabled.
//
// serverName is the host name to verify the server certificate against, not
// a URL. If it is empty, [net/http.Transport] takes the host from the request
// URL.
func (t *tlsConfig) MakeConfig(serverName string) (*tls.Config, error) {
	c := config.TLS{
		Enable:   t.Enable != nil && *t.Enable,
		Cert:     t.Cert,
		Key:      t.Key,
		Ca:       t.Ca,
		Insecure: t.Insecure != nil && *t.Insecure,
	}

	return c.MakeConfig(serverName)
}

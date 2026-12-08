package metrics

import "testing"

func TestPrometheusConfigValidate(t *testing.T) {
	const url = "http://prometheus:9090"
	const httpsUrl = "https://prometheus:9090"

	on, off := true, false

	tests := map[string]struct {
		config  PrometheusConfig
		wantErr bool
	}{
		"Empty":                {PrometheusConfig{}, false},
		"Url":                  {PrometheusConfig{Url: url}, false},
		"BasicAuth":            {PrometheusConfig{Url: url, Username: "u", Password: "p"}, false},
		"Token":                {PrometheusConfig{Url: url, Token: "t"}, false},
		"TokenFile":            {PrometheusConfig{Url: url, TokenFile: "/f"}, false},
		"UsernameOnly":         {PrometheusConfig{Url: url, Username: "u"}, true},
		"BasicAuthAndToken":    {PrometheusConfig{Url: url, Username: "u", Password: "p", Token: "t"}, true},
		"BasicAuthAndFile":     {PrometheusConfig{Url: url, Username: "u", Password: "p", TokenFile: "/f"}, true},
		"TokenAndFile":         {PrometheusConfig{Url: url, Token: "t", TokenFile: "/f"}, true},
		"BlankToken":           {PrometheusConfig{Url: url, Token: " \n"}, true},
		"NoUrlUsernameOnly":    {PrometheusConfig{Username: "u"}, true},
		"NoUrlBasicAuthToken":  {PrometheusConfig{Username: "u", Password: "p", Token: "t"}, true},
		"NoUrlBasicAuthFile":   {PrometheusConfig{Username: "u", Password: "p", TokenFile: "/f"}, true},
		"NoUrlTokenAndFile":    {PrometheusConfig{Token: "t", TokenFile: "/f"}, true},
		"NoUrlUsernameAndFile": {PrometheusConfig{Username: "u", TokenFile: "/f"}, true},
		"NoUrlBlankToken":      {PrometheusConfig{Token: " \n"}, true},
		"NoUrlBasicAuth":       {PrometheusConfig{Username: "u", Password: "p"}, false},
		"Tls":                  {PrometheusConfig{Url: httpsUrl, TlsOptions: tlsConfig{Enable: &on}}, false},
		"TlsUpperCaseScheme":   {PrometheusConfig{Url: "HTTPS://prometheus:9090", TlsOptions: tlsConfig{Enable: &on}}, false},
		"TlsHttpUrl":           {PrometheusConfig{Url: url, TlsOptions: tlsConfig{Enable: &on}}, true},
		"TlsCertAndKey":        {PrometheusConfig{Url: httpsUrl, TlsOptions: tlsConfig{Enable: &on, Cert: "c", Key: "k"}}, false},
		"NoUrlTls":             {PrometheusConfig{TlsOptions: tlsConfig{Enable: &on}}, false},
		"NoUrlTlsCa":           {PrometheusConfig{TlsOptions: tlsConfig{Enable: &on, Ca: "ca"}}, false},
		"NoUrlCaWithoutTls":    {PrometheusConfig{TlsOptions: tlsConfig{Ca: "ca"}}, true},
		"NoUrlCaTlsDisabled":   {PrometheusConfig{TlsOptions: tlsConfig{Enable: &off, Ca: "ca"}}, true},
		"NoUrlCertWithoutTls":  {PrometheusConfig{TlsOptions: tlsConfig{Cert: "c", Key: "k"}}, true},
		"NoUrlCertOnly":        {PrometheusConfig{TlsOptions: tlsConfig{Enable: &on, Cert: "c"}}, true},
		"NoUrlKeyOnly":         {PrometheusConfig{TlsOptions: tlsConfig{Enable: &on, Key: "k"}}, true},
		"NoUrlCertAndKey":      {PrometheusConfig{TlsOptions: tlsConfig{Enable: &on, Cert: "c", Key: "k"}}, false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if err := tt.config.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

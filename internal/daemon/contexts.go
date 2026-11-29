package daemon

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Remote contexts (M15, #143): `ade login <url>` stores an API token for a remote ADE in the
// credentials file. While a context is active, the CLI talks to that ADE instead of the local
// daemon.

// Context is a remote ADE.
type Context struct {
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
	// CAFile is a CA certificate for a self-signed remote listener (optional).
	CAFile string `yaml:"ca_file,omitempty"`
}

// Credentials is the credentials file.
type Credentials struct {
	// Current is the active context ("" = the local daemon).
	Current  string              `yaml:"current,omitempty"`
	Contexts map[string]*Context `yaml:"contexts,omitempty"`
}

// CredentialsPath is $ADE_CREDENTIALS or credentials.yaml next to the default config.
func CredentialsPath() (string, error) {
	if p := os.Getenv("ADE_CREDENTIALS"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ade", "credentials.yaml"), nil
}

// LoadCredentials reads the credentials file (empty if missing). It refuses a file that others
// can read.
func LoadCredentials() (*Credentials, error) {
	p, err := CredentialsPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p) //nolint:gosec // G304: the user's own file
	if errors.Is(err, fs.ErrNotExist) {
		return &Credentials{Contexts: map[string]*Context{}}, nil
	}
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(p); err == nil && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must only be readable by you (chmod 600)", p)
	}
	var c Credentials
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if c.Contexts == nil {
		c.Contexts = map[string]*Context{}
	}
	return &c, nil
}

// Save writes the file with mode 0600.
func (c *Credentials) Save() error {
	p, err := CredentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Names returns the context names, sorted.
func (c *Credentials) Names() []string {
	var out []string
	for n := range c.Contexts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ActiveContext returns the active remote context ($ADE_CONTEXT overrides the file; "local"
// means the local daemon), or nil.
func ActiveContext() (string, *Context, error) {
	name := os.Getenv("ADE_CONTEXT")
	if name == "local" {
		return "", nil, nil
	}
	creds, err := LoadCredentials()
	if err != nil {
		return "", nil, err
	}
	if name == "" {
		name = creds.Current
	}
	if name == "" {
		return "", nil, nil
	}
	ctx := creds.Contexts[name]
	if ctx == nil {
		return "", nil, fmt.Errorf("context %q not found – ade context list", name)
	}
	return name, ctx, nil
}

// HTTPClient returns a client that trusts the context's CA (if set) besides the system roots.
func (c *Context) HTTPClient() (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file %s: no certificate", c.CAFile)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{Transport: tr}, nil
}

func (c *Context) base() string { return strings.TrimSuffix(c.URL, "/") }

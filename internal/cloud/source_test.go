package cloud

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
)

func clearOSEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "OS_") {
			t.Setenv(k, "") // restores the original value after the test
			os.Unsetenv(k)
		}
	}
}

// A Horizon-style openrc uses user/project *domain* variables that
// gophercloud's AuthOptionsFromEnv ignores; make sure they are honoured.
func TestOpenRCVariables(t *testing.T) {
	clearOSEnv(t)
	t.Setenv("OS_AUTH_URL", "https://keystone.example:5000")
	t.Setenv("OS_PROJECT_ID", "p123")
	t.Setenv("OS_PROJECT_NAME", "my-project")
	t.Setenv("OS_USER_DOMAIN_NAME", "users")
	t.Setenv("OS_PROJECT_DOMAIN_ID", "d456")
	t.Setenv("OS_USERNAME", "alice")
	t.Setenv("OS_PASSWORD", "secret")
	t.Setenv("OS_REGION_NAME", "region-a")
	t.Setenv("OS_INTERFACE", "public")

	src, err := resolveSource(Options{})
	if err != nil {
		t.Fatal(err)
	}
	ao := src.ao
	if src.name != EnvCloudName || ao.IdentityEndpoint != "https://keystone.example:5000" || ao.Username != "alice" || ao.Password != "secret" {
		t.Errorf("credentials: %+v", ao)
	}
	if ao.DomainName != "users" {
		t.Errorf("user domain = %q, want users", ao.DomainName)
	}
	if ao.Scope == nil || ao.Scope.ProjectID != "p123" {
		t.Errorf("scope = %+v, want project p123", ao.Scope)
	}
	if src.eo.Region != "region-a" || src.eo.Availability != gophercloud.AvailabilityPublic {
		t.Errorf("endpoint opts = %+v", src.eo)
	}

	src, err = resolveSource(Options{Region: "other"})
	if err != nil || src.eo.Region != "other" {
		t.Errorf("region override: %+v %v", src.eo, err)
	}
}

func TestProjectNameScopeUsesProjectDomain(t *testing.T) {
	clearOSEnv(t)
	t.Setenv("OS_AUTH_URL", "https://keystone.example:5000/v3")
	t.Setenv("OS_PROJECT_NAME", "my-project")
	t.Setenv("OS_PROJECT_DOMAIN_NAME", "projects")
	t.Setenv("OS_USER_DOMAIN_NAME", "users")
	t.Setenv("OS_USERNAME", "alice")
	t.Setenv("OS_PASSWORD", "secret")
	src, err := resolveSource(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := src.ao.Scope; s == nil || s.ProjectName != "my-project" || s.DomainName != "projects" {
		t.Errorf("scope = %+v", s)
	}
}

func TestCloudsYAML(t *testing.T) {
	clearOSEnv(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "clouds.yaml")
	err := os.WriteFile(file, []byte(`clouds:
  prod:
    auth:
      auth_url: https://prod.example:5000
      username: bob
      password: pw
      project_id: abc
      user_domain_name: Default
    region_name: RegionOne
  lab:
    auth:
      auth_url: https://lab.example:5000
      application_credential_id: id
      application_credential_secret: s
    auth_type: v3applicationcredential
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OS_CLIENT_CONFIG_FILE", file)

	if got := CloudNames(); !slices.Equal(got, []string{"lab", "prod"}) {
		t.Errorf("cloud names = %v", got)
	}
	src, err := resolveSource(Options{Cloud: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if src.ao.Username != "bob" || src.eo.Region != "RegionOne" || src.ao.Scope.ProjectID != "abc" {
		t.Errorf("prod: %+v %+v", src.ao, src.eo)
	}
	if _, err := resolveSource(Options{Cloud: "missing"}); err == nil {
		t.Error("expected an error for an unknown cloud")
	}

	t.Setenv("OS_AUTH_URL", "https://x")
	if got := CloudNames(); got[0] != EnvCloudName {
		t.Errorf("openrc should be listed first when OS_AUTH_URL is set: %v", got)
	}
}

func TestNoCredentials(t *testing.T) {
	clearOSEnv(t)
	t.Setenv("OS_CLIENT_CONFIG_FILE", filepath.Join(t.TempDir(), "none.yaml"))
	if _, err := resolveSource(Options{}); err == nil {
		t.Fatal("expected an error without credentials")
	}
}

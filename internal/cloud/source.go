package cloud

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/config/clouds"
	"sigs.k8s.io/yaml"
)

// EnvCloudName is the pseudo cloud name used for OS_* environment variables.
const EnvCloudName = "openrc"

type source struct {
	name string
	ao   gophercloud.AuthOptions
	eo   gophercloud.EndpointOpts
	tls  *tls.Config
}

func resolveSource(opts Options) (source, error) {
	name := opts.Cloud
	if name == "" {
		name = os.Getenv("OS_CLOUD")
	}
	var popts []clouds.ParseOption
	if opts.Region != "" {
		popts = append(popts, clouds.WithRegion(opts.Region))
	}
	if name != "" && name != EnvCloudName {
		ao, eo, tlsCfg, err := clouds.Parse(append(popts, clouds.WithCloudName(name))...)
		if err != nil {
			return source{}, fmt.Errorf("loading cloud %q from clouds.yaml: %w", name, err)
		}
		return source{name, ao, eo, tlsCfg}, nil
	}
	if os.Getenv("OS_AUTH_URL") == "" {
		return source{}, errors.New("no cloud selected: pass --cloud, set OS_CLOUD, or source an openrc file")
	}
	// Feed the OS_* variables through gophercloud's clouds.yaml parser so that
	// user/project domains and scopes are handled exactly like clouds.yaml.
	doc, err := json.Marshal(clouds.Clouds{Clouds: map[string]clouds.Cloud{EnvCloudName: cloudFromEnv()}})
	if err != nil {
		return source{}, err
	}
	popts = append(popts,
		clouds.WithCloudName(EnvCloudName),
		clouds.WithCloudsYAML(bytes.NewReader(doc)),
		clouds.WithSecureYAML(bytes.NewReader([]byte("{}"))),
		clouds.WithCloudsPublicYAML(bytes.NewReader([]byte("{}"))),
	)
	ao, eo, tlsCfg, err := clouds.Parse(popts...)
	if err != nil {
		return source{}, fmt.Errorf("reading OS_* environment: %w", err)
	}
	return source{EnvCloudName, ao, eo, tlsCfg}, nil
}

func env(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func cloudFromEnv() clouds.Cloud {
	c := clouds.Cloud{
		AuthInfo: &clouds.AuthInfo{
			AuthURL:                     env("OS_AUTH_URL"),
			Token:                       env("OS_TOKEN"),
			Username:                    env("OS_USERNAME"),
			UserID:                      env("OS_USER_ID", "OS_USERID"),
			Password:                    env("OS_PASSWORD"),
			ApplicationCredentialID:     env("OS_APPLICATION_CREDENTIAL_ID"),
			ApplicationCredentialName:   env("OS_APPLICATION_CREDENTIAL_NAME"),
			ApplicationCredentialSecret: env("OS_APPLICATION_CREDENTIAL_SECRET"),
			SystemScope:                 env("OS_SYSTEM_SCOPE"),
			ProjectName:                 env("OS_PROJECT_NAME", "OS_TENANT_NAME"),
			ProjectID:                   env("OS_PROJECT_ID", "OS_TENANT_ID"),
			UserDomainName:              env("OS_USER_DOMAIN_NAME"),
			UserDomainID:                env("OS_USER_DOMAIN_ID"),
			ProjectDomainName:           env("OS_PROJECT_DOMAIN_NAME"),
			ProjectDomainID:             env("OS_PROJECT_DOMAIN_ID"),
			DomainName:                  env("OS_DOMAIN_NAME"),
			DomainID:                    env("OS_DOMAIN_ID"),
			TrustID:                     env("OS_TRUST_ID"),
		},
		RegionName:     env("OS_REGION_NAME"),
		Interface:      env("OS_INTERFACE", "OS_ENDPOINT_TYPE"),
		CACertFile:     env("OS_CACERT"),
		ClientCertFile: env("OS_CERT"),
		ClientKeyFile:  env("OS_KEY"),
	}
	if v := env("OS_INSECURE"); v != "" {
		if insecure, err := strconv.ParseBool(v); err == nil {
			verify := !insecure
			c.Verify = &verify
		}
	}
	return c
}

// CloudNames lists the selectable clouds: entries of the first clouds.yaml
// found (same search order as python-openstackclient), plus "openrc" when
// OS_AUTH_URL is set.
func CloudNames() []string {
	var names []string
	for _, p := range cloudsYAMLPaths() {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var doc struct {
			Clouds map[string]json.RawMessage `json:"clouds"`
		}
		if yaml.Unmarshal(b, &doc) == nil {
			for n := range doc.Clouds {
				names = append(names, n)
			}
		}
		break
	}
	slices.Sort(names)
	if os.Getenv("OS_AUTH_URL") != "" {
		names = append([]string{EnvCloudName}, names...)
	}
	return names
}

func cloudsYAMLPaths() []string {
	if p := os.Getenv("OS_CLIENT_CONFIG_FILE"); p != "" {
		return []string{p}
	}
	paths := []string{"clouds.yaml"}
	if dir, err := os.UserConfigDir(); err == nil {
		paths = append(paths, filepath.Join(dir, "openstack", "clouds.yaml"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		// python-openstackclient uses ~/.config on macOS too.
		p := filepath.Join(home, ".config", "openstack", "clouds.yaml")
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	paths = append(paths, "/etc/openstack/clouds.yaml")
	return slices.DeleteFunc(paths, func(p string) bool { return strings.TrimSpace(p) == "" })
}

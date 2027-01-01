package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// kubernetes finds the servers of a cluster as services of Kubernetes. Each
// server has one.
type kubernetes struct {
	address                     string
	authority, token, namespace string // files
	domain, labels, port        string
}

func kubernetesOfSettings() kubernetes {
	text := func(name string) string {
		value, _ := cypher.SettingAtStartup(cypher.KubernetesSettings + name)
		return value
	}
	return kubernetes{
		address: address(cypher.KubernetesSettings+"address", cypher.DefaultAdvertisedSetting, "443"), authority: text("ca_crt"),
		token: text("token"), namespace: text("namespace"), domain: text("cluster_domain"), labels: text("label_selector"),
		port: text("discovery.service_port_name"),
	}
}

type serviceList struct {
	Message string `json:"message"` // of an error
	Items   []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Ports []struct {
				Name string `json:"name"`
				Port int    `json:"port"`
			} `json:"ports"`
		} `json:"spec"`
	} `json:"items"`
}

// findServers reads the files each time, as Kubernetes replaces the token.
func (k kubernetes) findServers(ctx context.Context) ([]string, error) {
	authority, err := os.ReadFile(k.authority)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		return nil, fmt.Errorf("the file %s has no certificate", k.authority)
	}
	token, err := os.ReadFile(k.token)
	if err != nil {
		return nil, err
	}
	name, err := os.ReadFile(k.namespace)
	if err != nil {
		return nil, err
	}
	namespace := strings.TrimSpace(string(name))
	source := url.URL{
		Scheme: "https", Host: k.address, Path: "/api/v1/namespaces/" + namespace + "/services",
		RawQuery: url.Values{"labelSelector": {k.labels}}.Encode(),
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	var services serviceList
	err = json.NewDecoder(io.LimitReader(response.Body, 64<<20)).Decode(&services)
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the API of Kubernetes does not list the services: %s", cmp.Or(services.Message, response.Status))
	}
	if err != nil {
		return nil, err
	}
	var found []string
	for _, service := range services.Items {
		for _, port := range service.Spec.Ports {
			if port.Name == k.port {
				found = append(found, net.JoinHostPort(service.Metadata.Name+"."+namespace+".svc."+k.domain, strconv.Itoa(port.Port)))
			}
		}
	}
	slices.Sort(found)
	return found, nil
}

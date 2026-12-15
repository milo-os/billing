// SPDX-License-Identifier: AGPL-3.0-only

package usagereport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	usagev1alpha1 "go.miloapis.com/billing/api/usage/v1alpha1"
	billingv1alpha1 "go.miloapis.com/billing/api/v1alpha1"
)

// Scope is where a request is made. A project query is made in the
// project's own context and only sees that project's usage.
type Scope struct {
	Org     string
	Project string
}

// ControlPlane is the Milo path for the scope's control plane.
func (s Scope) ControlPlane() string {
	if s.Project != "" {
		return "/apis/resourcemanager.miloapis.com/v1alpha1/projects/" + s.Project + "/control-plane"
	}
	return "/apis/resourcemanager.miloapis.com/v1alpha1/organizations/" + s.Org + "/control-plane"
}

func (s Scope) String() string {
	if s.Project != "" {
		return "project " + s.Project
	}
	return "organization " + s.Org
}

// Client reads usage through Milo as one caller. It holds no credential of
// its own: Token returns the caller's, fresh for every request.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	Token   func() (string, error)
	// UserAgent names the calling program on every request. Each caller sets
	// its own; empty leaves whatever HTTP's transport sends.
	UserAgent string
}

// UserAgent builds a caller's User-Agent, "<product>/<version> (<os>/<arch>)".
// The platform attributes a request to a client by the product token alone.
func UserAgent(product, version string) string {
	version = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("._+-", r):
			return r
		}
		return -1
	}, version)
	if version == "" {
		version = "dev"
	}
	return fmt.Sprintf("%s/%s (%s/%s)", product, version, runtime.GOOS, runtime.GOARCH)
}

// QueryUsage makes a UsageQuery in the scope's context.
func (c *Client) QueryUsage(ctx context.Context, s Scope, spec usagev1alpha1.UsageQuerySpec) (*usagev1alpha1.UsageQuery, error) {
	body := usagev1alpha1.UsageQuery{Spec: spec}
	body.APIVersion = usagev1alpha1.GroupVersion.String()
	body.Kind = "UsageQuery"
	var out usagev1alpha1.UsageQuery
	path := s.ControlPlane() + "/apis/usage.billing.miloapis.com/v1alpha1/usagequeries"
	if err := c.Do(ctx, http.MethodPost, path, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListMeterDefinitions lists the platform's meter catalog.
func (c *Client) ListMeterDefinitions(ctx context.Context) ([]billingv1alpha1.MeterDefinition, error) {
	var out billingv1alpha1.MeterDefinitionList
	if err := c.Do(ctx, http.MethodGet, "/apis/billing.miloapis.com/v1alpha1/meterdefinitions", nil, &out); err != nil {
		return nil, fmt.Errorf("listing meter definitions: %w", err)
	}
	return out.Items, nil
}

// ProjectOrganization returns the organization a project belongs to.
func (c *Client) ProjectOrganization(ctx context.Context, project string) (string, error) {
	var out struct {
		Spec struct {
			OwnerRef struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"ownerRef"`
		} `json:"spec"`
	}
	if err := c.Do(ctx, http.MethodGet, "/apis/resourcemanager.miloapis.com/v1alpha1/projects/"+project, nil, &out); err != nil {
		return "", err
	}
	if out.Spec.OwnerRef.Kind != "Organization" || out.Spec.OwnerRef.Name == "" {
		return "", fmt.Errorf("project %s has no owning organization", project)
	}
	return out.Spec.OwnerRef.Name, nil
}

// PaymentTerms returns the terms the billing cycles of the scope's billing
// account follow (see CycleTerms), or nil when they can't be read (callers
// fall back to calendar months). A project uses its bound account; an
// organization its first Ready account, or its first account when none are
// Ready yet.
func (c *Client) PaymentTerms(ctx context.Context, s Scope) *billingv1alpha1.PaymentTerms {
	if s.Org == "" {
		return nil
	}
	accountName := ""
	if s.Project != "" {
		name, err := c.projectAccountName(ctx, s.Org, s.Project)
		if err != nil || name == "" {
			return nil
		}
		accountName = name
	}

	accounts, err := c.ListBillingAccounts(ctx, s.Org)
	if err != nil {
		return nil
	}
	var chosen *billingv1alpha1.BillingAccount
	for i := range accounts {
		a := &accounts[i]
		switch {
		case accountName != "":
			if a.Name == accountName {
				chosen = a
			}
		case a.Status.Phase == billingv1alpha1.BillingAccountPhaseReady && chosen == nil:
			chosen = a
		}
	}
	if chosen == nil && accountName == "" && len(accounts) > 0 {
		chosen = &accounts[0]
	}
	if chosen == nil {
		return nil
	}
	return CycleTerms(chosen, time.Now())
}

// APIError is a non-2xx response, with the server's message when it sent a
// Kubernetes Status.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

// Do sends one request as the caller and decodes a JSON response into out.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	token, err := c.Token()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &status)
		return &APIError{Status: resp.StatusCode, Message: status.Message}
	}
	return json.Unmarshal(data, out)
}

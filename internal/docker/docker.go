// Package docker owns all access to the Docker Engine: containers, networks, images and builds.
package docker

import (
	"context"
	"fmt"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// Label keys on every object kajo creates. Labels serve cleanup and
// debugging; desired state lives in the daemon's database.
const (
	LabelManaged = "dev.kajo.managed"
	LabelRole    = "dev.kajo.role"
	LabelApp     = "dev.kajo.app"
	LabelEnv     = "dev.kajo.env"
	LabelService = "dev.kajo.service"
	LabelRelease = "dev.kajo.release"
	LabelOp      = "dev.kajo.op"
)

// Role is the dev.kajo.role label value.
type Role string

// Roles of kajo-managed objects.
const (
	RoleApp   Role = "app"
	RoleBuild Role = "build"
	RoleCaddy Role = "caddy"
)

// Client talks to the Docker Engine API.
type Client struct {
	api  *client.Client
	host string
}

// New connects to the Docker Engine at host (for example unix:///var/run/docker.sock).
func New(host string) (*Client, error) {
	c, err := client.New(client.WithHost(host))
	if err != nil {
		return nil, fmt.Errorf("docker client: %w", err)
	}
	return &Client{api: c, host: host}, nil
}

// Close releases the client's connections.
func (c *Client) Close() error { return c.api.Close() }

// Container is a kajo-managed container as listed by Docker.
type Container struct {
	ID     string
	Name   string
	Labels map[string]string
	State  string
}

// ListManaged returns kajo-managed containers with role, running or not.
func (c *Client) ListManaged(ctx context.Context, role Role) ([]Container, error) {
	f := client.Filters{}.Add("label", LabelManaged+"=true", LabelRole+"="+string(role))
	res, err := c.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	out := make([]Container, 0, len(res.Items))
	for _, s := range res.Items {
		name := ""
		if len(s.Names) > 0 {
			name = strings.TrimPrefix(s.Names[0], "/")
		}
		out = append(out, Container{ID: s.ID, Name: name, Labels: s.Labels, State: string(s.State)})
	}
	return out, nil
}

// RemoveContainer force-removes a container, ignoring one that is already gone.
func (c *Client) RemoveContainer(ctx context.Context, id string) error {
	_, err := c.api.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("remove container %s: %w", id, err)
	}
	return nil
}

func isNotFound(err error) bool { return cerrdefs.IsNotFound(err) }

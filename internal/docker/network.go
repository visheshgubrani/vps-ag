package docker

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"strings"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// NetworkName is the Docker network of one app environment (C18).
func NetworkName(app, env string) string { return "kajo-" + app + "-" + env }

// UpstreamAlias is the network alias Caddy dials for one service of one
// runtime generation (D015): unique on the server because it carries the
// operation ID, and at most 63 characters for services of up to 40.
func UpstreamAlias(opID, service string) string {
	hex := strings.ReplaceAll(opID, "-", "")
	if len(hex) > 20 {
		hex = hex[len(hex)-20:]
	}
	return "k" + hex + "-" + service
}

// NetworkSpec describes an app network.
type NetworkSpec struct {
	Name   string
	Subnet netip.Prefix
	Labels map[string]string
}

// EnsureNetwork creates a bridge network with an explicit subnet (D021)
// unless one with the name exists.
func (c *Client) EnsureNetwork(ctx context.Context, spec NetworkSpec) error {
	if _, err := c.api.NetworkInspect(ctx, spec.Name, client.NetworkInspectOptions{}); err == nil {
		return nil
	} else if !isNotFound(err) {
		return fmt.Errorf("inspect network %s: %w", spec.Name, err)
	}
	labels := map[string]string{LabelManaged: "true"}
	maps.Copy(labels, spec.Labels)
	_, err := c.api.NetworkCreate(ctx, spec.Name, client.NetworkCreateOptions{
		Driver: "bridge",
		IPAM:   &network.IPAM{Config: []network.IPAMConfig{{Subnet: spec.Subnet}}},
		Labels: labels,
	})
	if err != nil {
		// A concurrent create of the same name may have won.
		if _, ierr := c.api.NetworkInspect(ctx, spec.Name, client.NetworkInspectOptions{}); ierr == nil {
			return nil
		}
		return fmt.Errorf("create network %s: %w", spec.Name, err)
	}
	return nil
}

// RemoveNetwork removes a network, ignoring one that is already gone.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	_, err := c.api.NetworkRemove(ctx, name, client.NetworkRemoveOptions{})
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("remove network %s: %w", name, err)
	}
	return nil
}

// ConnectNetwork attaches a container to a network unless it is attached.
func (c *Client) ConnectNetwork(ctx context.Context, networkName, containerName string, aliases ...string) error {
	info, err := c.api.ContainerInspect(ctx, containerName, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", containerName, err)
	}
	if ns := info.Container.NetworkSettings; ns != nil {
		if _, ok := ns.Networks[networkName]; ok {
			return nil
		}
	}
	_, err = c.api.NetworkConnect(ctx, networkName, client.NetworkConnectOptions{
		Container:      containerName,
		EndpointConfig: &network.EndpointSettings{Aliases: aliases},
	})
	if err != nil {
		return fmt.Errorf("connect %s to %s: %w", containerName, networkName, err)
	}
	return nil
}

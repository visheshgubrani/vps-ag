package docker

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// Publish binds a container TCP port to a host address.
type Publish struct {
	HostIP        netip.Addr // the zero Addr binds every address
	HostPort      uint16
	ContainerPort uint16
}

// Mount is a named volume (Volume set) or a host directory (Bind set).
type Mount struct {
	Volume string
	Bind   string
	Target string
}

// ContainerSpec describes a container kajo runs.
type ContainerSpec struct {
	Name        string
	Image       string
	Cmd         []string
	Env         []string
	Labels      map[string]string
	Network     string
	Aliases     []string
	MemoryBytes int64
	OOMScoreAdj int
	Restart     bool // restart unless stopped
	Publish     []Publish
	Mounts      []Mount
}

// RunContainer creates and starts a container on spec.Network.
func (c *Client) RunContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	labels := map[string]string{LabelManaged: "true"}
	maps.Copy(labels, spec.Labels)
	host := &container.HostConfig{
		Memory:      spec.MemoryBytes,
		OomScoreAdj: spec.OOMScoreAdj,
		// Bounded logs, so a chatty app can't fill the disk.
		LogConfig: container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
	}
	if spec.Restart {
		host.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}
	}
	exposed := network.PortSet{}
	if len(spec.Publish) > 0 {
		host.PortBindings = network.PortMap{}
	}
	for _, p := range spec.Publish {
		port, err := network.ParsePort(strconv.Itoa(int(p.ContainerPort)) + "/tcp")
		if err != nil {
			return "", fmt.Errorf("container %s: %w", spec.Name, err)
		}
		exposed[port] = struct{}{}
		host.PortBindings[port] = append(host.PortBindings[port],
			network.PortBinding{HostIP: p.HostIP, HostPort: strconv.Itoa(int(p.HostPort))})
	}
	for _, m := range spec.Mounts {
		mt := mount.Mount{Type: mount.TypeVolume, Source: m.Volume, Target: m.Target}
		if m.Bind != "" {
			mt = mount.Mount{Type: mount.TypeBind, Source: m.Bind, Target: m.Target}
		}
		host.Mounts = append(host.Mounts, mt)
	}
	var netCfg *network.NetworkingConfig
	if spec.Network != "" {
		host.NetworkMode = container.NetworkMode(spec.Network)
		netCfg = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			spec.Network: {Aliases: spec.Aliases},
		}}
	}
	res, err := c.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: spec.Name,
		Config: &container.Config{
			Image: spec.Image, Cmd: spec.Cmd, Env: spec.Env, Labels: labels, ExposedPorts: exposed,
		},
		HostConfig:       host,
		NetworkingConfig: netCfg,
	})
	if err != nil {
		return "", fmt.Errorf("create container %s: %w", spec.Name, err)
	}
	if _, err := c.api.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return res.ID, fmt.Errorf("start container %s: %w", spec.Name, err)
	}
	return res.ID, nil
}

// ContainerInfo is the inspected state of one container.
type ContainerInfo struct {
	ID        string
	Running   bool
	ExitCode  int
	OOMKilled bool
	StartedAt time.Time
	Networks  []string
	// IPs maps each attached network to the container's IPv4 address on it.
	IPs map[string]netip.Addr
}

// InspectContainer returns a container's state; found is false if it doesn't exist.
func (c *Client) InspectContainer(ctx context.Context, name string) (info ContainerInfo, found bool, err error) {
	res, err := c.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if isNotFound(err) {
		return ContainerInfo{}, false, nil
	}
	if err != nil {
		return ContainerInfo{}, false, fmt.Errorf("inspect container %s: %w", name, err)
	}
	ct := res.Container
	info.ID = ct.ID
	if ct.State != nil {
		info.Running = ct.State.Running
		info.ExitCode, info.OOMKilled = ct.State.ExitCode, ct.State.OOMKilled
		info.StartedAt, _ = time.Parse(time.RFC3339Nano, ct.State.StartedAt)
	}
	if ct.NetworkSettings != nil {
		info.IPs = map[string]netip.Addr{}
		for n, ep := range ct.NetworkSettings.Networks {
			info.Networks = append(info.Networks, n)
			if ep != nil {
				info.IPs[n] = ep.IPAddress
			}
		}
	}
	return info, true, nil
}

// StartContainer starts a stopped container.
func (c *Client) StartContainer(ctx context.Context, name string) error {
	if _, err := c.api.ContainerStart(ctx, name, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start container %s: %w", name, err)
	}
	return nil
}

// EnsureImage pulls ref unless it is present.
func (c *Client) EnsureImage(ctx context.Context, ref string) error {
	if _, err := c.api.ImageInspect(ctx, ref); err == nil {
		return nil
	}
	pull, err := c.api.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	if err := pull.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

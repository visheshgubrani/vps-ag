package install

import "fmt"

func writeUnits(opt Options, memory int64) error {
	files := map[string]string{
		unitPath:    daemonUnit,
		slicePath:   fmt.Sprintf(buildSlice, memory/2),
		tmpfilesCfg: tmpfiles,
	}
	for p, content := range files {
		if err := writeFile(opt.path(p), []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// daemonUnit starts the daemon after Docker. OOMScoreAdjust protects it, so
// the kernel kills an app first. Stopping it never stops containers:
// they belong to Docker.
const daemonUnit = `[Unit]
Description=kajo daemon
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/kajo daemon
Restart=always
RestartSec=2
OOMScoreAdjust=-900
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
`

// buildSlice caps the memory of image builds at half the RAM.
const buildSlice = `[Unit]
Description=kajo image builds

[Slice]
MemoryAccounting=yes
MemoryMax=%d
MemorySwapMax=0
`

// tmpfiles creates Caddy's admin socket directory at boot, before Docker
// restarts Caddy with --resume.
const tmpfiles = `d /run/kajo 0700 root root -
d /run/kajo/caddy 0700 root root -
`

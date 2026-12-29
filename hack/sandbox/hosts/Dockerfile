# An empty server: Ubuntu under systemd, nothing of kuso's on it.
ARG BASE=public.ecr.aws/docker/library/ubuntu:24.04
FROM ${BASE}
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -yq --no-install-recommends \
      systemd systemd-sysv dbus ca-certificates curl openssl sudo iptables iproute2 kmod procps jq \
    && rm -rf /var/lib/apt/lists/* \
    && systemctl mask systemd-resolved systemd-networkd systemd-logind getty.target console-getty.service
# Docker bind-mounts /etc/hosts; the installer edits it with sed -i, which
# needs a file it can rename.
RUN printf '%s\n' '[Unit]' 'DefaultDependencies=no' 'Before=sysinit.target' \
      '[Service]' 'Type=oneshot' \
      'ExecStart=/bin/sh -c "cp /etc/hosts /etc/hosts.real && umount /etc/hosts && mv /etc/hosts.real /etc/hosts"' \
      '[Install]' 'WantedBy=sysinit.target' > /etc/systemd/system/own-hosts.service \
    && systemctl enable own-hosts.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]

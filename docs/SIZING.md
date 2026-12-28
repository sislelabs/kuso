# Sizing

What a kuso box needs, what the installer reserves, and how it splits the disk.

## CPU and memory

The smallest box kuso is sized for is 2 vCPU and 4 GB of RAM. That fits kuso, a small app, its database and one build at a time. The installer warns on anything smaller, and its final summary shows how much CPU and memory is left for your apps.

Idle, a fresh install uses about 1.6 GiB of memory: k3s takes about 0.9 GiB, containerd 0.2 GiB and kuso's own pods 0.5 GiB. CPU use is around 0.1 core.

Kubernetes schedules by what pods reserve rather than what they use, and the platform reserves about 1 core and 1.8 GiB. On a 2 GB box that leaves no room for an app, so 4 GB is the real floor.

## Memory kept free for k3s

k3s and containerd run outside any pod, so the installer tells Kubernetes to keep their memory free:

| Node | Reserved |
| --- | --- |
| Server | 512 MiB plus 1/16 of RAM (768 MiB to 1 GiB) |
| Joined node | 384 MiB plus 1/32 of RAM (512 to 768 MiB) |

It goes in a kubelet drop-in, `/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-kuso-system-reserved.conf`, written only when k3s is first installed. Older installs don't have it, and upgrading doesn't add it, because the change needs a k3s restart.

To add it yourself, write that file on each node with the size from the table:

```yaml
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
systemReserved:
  memory: 1024Mi
```

Then, at a quiet time, run `systemctl restart k3s` on the server or `systemctl restart k3s-agent` on a worker. Running pods keep going through the restart. Afterwards, check that `kuso-buildkitd` came back on build nodes: an old daemon process can hold its lock.

## Disk

Disk is sized from what's free when you install. With less than 96 GB free, all four sizes shrink in step to fit in half the free disk, down to the minimum.

| | 96 GB free or more | 40 GB VPS with 32 GiB free | Minimum |
| --- | --- | --- | --- |
| Build cache (cap) | 16 GB | 5 GB | 4 GB |
| Image registry | 20 GiB | 6 GiB | 5 GiB |
| kuso's own database | 10 GiB | 3 GiB | 2 GiB |
| Metrics | 2 GB | 682 MB | 512 MB |

Re-running the installer keeps the sizes it chose the first time. `KUSO_REGISTRY_STORAGE` sets the registry's size on a fresh install.

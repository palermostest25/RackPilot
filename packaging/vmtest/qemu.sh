#!/usr/bin/env bash
# Boots the disposable Debian VM. Run from this directory (see README.md).
exec qemu-system-x86_64 -m 1536 -cpu max -smp 2 -nic none -display none -serial unix:console,server=on,wait=off -drive file=debian-13-nocloud-amd64.qcow2,format=qcow2,if=virtio,snapshot=on -drive file=disk,format=raw,if=virtio -virtfs local,path=share,mount_tag=rp,security_model=none,readonly=on -monitor none

# Tailscale in Quick Settings

Tap the **nine-dot Tailscale tile** to see the tablet’s connection, address, tailnet and peers. The tile appears selected while connected.

| Control or status | Meaning |
| --- | --- |
| **Connection switch** | Connect or disconnect using the existing Tailscale login. Disconnecting also closes SSH sessions that use the tablet’s Tailscale address. |
| **Active** / **Online** | Active peers recently exchanged traffic with the tablet. Online peers are available. The panel shows the route when Tailscale reports one. |
| **Device row** / **Show offline** | Tap a device for its address. Enable the filter to see offline peers. |

## Install and manage

Install Tailscale through Vellum first. Build and install this tile from `extensions/tailscale/` using the [tablet setup](../../README.md#tablet-setup). The tile uses the existing `tailscaled` socket and polls while its UI is open.

With Universal Clipboard installed, swipe down from the upper-right corner to open Quick Settings in a notebook. From the extension directory, use `python3 scripts/device.py update` or `python3 scripts/device.py uninstall` to manage the tile.

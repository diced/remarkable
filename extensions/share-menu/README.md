# Share Menu

In a notebook or PDF, open **… → Share → Copy page to PC**. Paste the PNG on your paired Mac or Windows PC. The copy includes off-screen content and annotations, with no toolbar or menus. Automatic sync can stay off.

The menu keeps **Present with Screen Share** and replaces **Send by email** and **Convert and Share**. The tablet uses its native Capture renderer. For pages over 8 million pixels or PNGs over 8 MiB, use **Selection → Capture** to copy a smaller area.

## Install

Update [Universal Clipboard](../clipboard/README.md) first. Then run these commands from `extensions/share-menu/` and reload xochitl through XOVI.

```sh
python3 scripts/build-tablet.py
python3 scripts/device.py install
```

Use `update` for a later build or `rollback` to restore the previous one. To restore the stock Share menu, run `python3 scripts/device.py uninstall`. Reload xochitl through XOVI after a change.

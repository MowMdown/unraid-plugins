# ugreen-ups

UPS support for the UGREEN US3000 (USB 2b89:ffff) on Unraid, without NUT or
apcupsd. Settings → User Utilities → UGREEN UPS.

- Reads the UPS straight over USB HID (`/dev/hidraw`), and trusts only what it
  reports right: AC present, charge, load and "shutdown imminent". Its own
  charging/discharging flags are wrong (it always says discharging), which is
  what trips up NUT.
- Shuts Unraid down cleanly after a set time on battery or at a set charge,
  whichever comes first; never on a missing reading.
- Unraid notifications for on battery, power restored, low battery and
  shutdown; a power event log.
- A battery in Unraid's footer: charge, charging, on battery; a dashboard tile.
- NUT server: other machines (Home Assistant, Proxmox, Synology, upsmon) can
  watch this UPS and shut down first.
- NUT client: also shut down for a UPS on another NUT server (FSD, low battery
  or minutes on battery).

NUT and apcupsd must not use the UPS at the same time: turn their UPS service
off. Works on any Unraid server the US3000 is plugged into.

## License

Copyright (C) 2026 MowMdown. Licensed under the GNU General Public License, version 3 only (GPL-3.0-only); see [LICENSE](../LICENSE).

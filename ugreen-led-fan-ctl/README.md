# ugreen-led-fan-ctl

LED and fan control for UGREEN NAS on Unraid, without kernel drivers.
Settings → User Utilities → UGREEN FAN-LED CTL.

- **LEDs** over the stock `i2c-dev` module: disk LEDs by temperature,
  fullness or one color, with errors in red and sleeping disks breathing,
  dimmed or off; a power LED for the array and pool state; a network LED for
  link speed and traffic; one brightness for all, night mode, and Find
  (a rainbow on one bay's LED). Disks can be assigned to bays by hand.
- **Fan** through the ITE IT8613E's registers: BIOS control (default), a curve
  over CPU, HDD and SSD temperatures, or a fixed speed. Stopping hands the fan
  back to the BIOS. The it87 module is never loaded, and must not be.

Installs only on a UGREEN system. Tested on a DXP2800 (2 bays); the bay
count for DXP4800/6800/8800 comes from the model name.

## Credits

This plugin grew out of **ich777**'s
[UGREEN LED Driver plugin](https://github.com/ich777/unraid-ugreenleds-driver)
(archived), reworked to run without kernel drivers. Thanks also to:

- [miskcoo/ugreen_leds_controller](https://github.com/miskcoo/ugreen_leds_controller)
  for the LED controller's protocol
- [ugreen-nas-control](https://github.com/ugreen-nas-control/ugreen-nas-control)
  for the fan chip's register map

All three are MIT licensed; their notices are in [src/NOTICE](src/NOTICE) and
installed with the plugin.

Bundles the Slackware package of i2c-tools 4.3 (GPL-2.0;
[source](https://git.kernel.org/pub/scm/utils/i2c-tools/i2c-tools.git)) for
`i2cget` and `i2cset`, installed only when they are missing.

## License

Copyright (C) 2026 MowMdown. Licensed under the GNU General Public License, version 3 only (GPL-3.0-only); see [LICENSE](../LICENSE).
The MIT licensed parts listed above keep their own notices, and i2c-tools its own license.

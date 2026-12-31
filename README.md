# Not Always Dead

An Unraid plugin that walks a mechanical hard drive through Wendell's procedure from Level1Techs,
[Mechanical Drive Bad Sectors: The Drive is Not Always Dead (A Primer)](https://forum.level1techs.com/t/mechanical-drive-bad-sectors-the-drive-is-not-always-dead-a-primer/255113).

All credit for the procedure goes to **Wendell** and **[Level1Techs](https://level1techs.com)**. This plugin only
runs those steps for you on Unraid and shows where it is.

Use it on a drive that dropped out of the array with read errors, or on a new drive before you trust it with data.

## About

**What it does.** Not Always Dead checks mechanical hard drives for bad sectors and repairs them when it can. A
drive that throws read errors, or gets kicked out of the array, is not always dead. Often it has a few sectors it
can no longer read (shown in SMART as *pending* sectors). When those sectors are written again, the drive either
stores the data there successfully or swaps the sector for one of its spares (a *reallocated* sector). After that,
many drives test clean again and stay that way. Others keep growing new bad sectors, and those should be replaced.

**How it works.** The app runs the guide's steps for you, one after another, and shows where it is:

1. Reads the drive's SMART data as a baseline to compare against at the end.
2. Runs the drive's extended self-test, which reads the whole surface and logs the first bad sector it finds.
3. Looks in the kernel log for read errors that name sectors on this drive.
4. Reads each suspect sector to confirm which are really bad.
5. Rewrites the bad sectors (repair only) so the drive can fix or remap them.
6. Reads the sectors around each bad one: bad sectors are often clustered, and a read that is slow is a warning sign.
7. Rewrites the bad neighbors and runs the extended self-test again (repair only).
8. If pending or unreadable sectors remain, overwrites the whole drive (repair and burn-in only).
9. Reads SMART again and compares it with the baseline to give a verdict: healthy, keep an eye on it, or replace.

**Check only** never writes and works on any drive, array disks included. **Check and repair** and **New drive
burn-in** write to the drive, so they only run on hard drives that Unraid is not using (unassigned and unmounted),
after a warning, a tickbox, typing the drive's serial number and a final confirmation.

**What it is based on.** The procedure is Wendell's, from Level1Techs:
[Mechanical Drive Bad Sectors: The Drive is Not Always Dead (A Primer)](https://forum.level1techs.com/t/mechanical-drive-bad-sectors-the-drive-is-not-always-dead-a-primer/255113).
All credit for it goes to Wendell and [Level1Techs](https://level1techs.com); this app only runs those steps on
Unraid and shows the progress. It uses [smartmontools](https://www.smartmontools.org) (smartctl) for SMART and
self-tests, hdparm for single-sector reads and writes, and [fio](https://github.com/axboe/fio) by Jens Axboe for
the full overwrite, as the guide does.

**Made by** f3bandit.

## Using it

Open **Tools → Not Always Dead**, click a drive, pick what to do and press Start. The page shows the drive's
model, serial, size, temperature, hours and SMART health, which of the guide's steps is running, its progress and
time left, SMART at the start of the job next to the values now, every problem sector it found, and the log.

| Step | What happens | Writes? |
|---|---|---|
| 1 Baseline SMART | `smartctl -x`, kept to compare against at the end | no |
| 2 Extended self-test | `smartctl --test=long`; the self-test log gives the first bad LBA | no |
| 3 Kernel log check | I/O errors in dmesg and the syslog that name sectors on this drive | no |
| 4 Read-test suspects | `hdparm --read-sector` on every suspect LBA | no |
| 5 Rewrite bad sectors | `hdparm --write-sector` over the whole physical sector, then read it back | **yes** |
| 6 Probe neighbors | reads the LBAs around each bad one; slow reads are flagged | no |
| 7 Repair neighbors | rewrites the bad neighbors, then another extended self-test | **yes** |
| 8 Full overwrite | Wendell's `fio` command over the whole drive, when sectors are still pending or unreadable | **yes** |
| 9 Recheck and verdict | SMART again (and a final extended self-test after repairs), compared with the baseline | no |

Three plans:

- **Check only**: steps 1, 2, 3, 4, 6 and 9. Never writes. Works on any drive, array disks included.
- **Check and repair**: all steps; the full overwrite runs only when the guide calls for it (or always / never, your choice).
- **New drive burn-in**: extended self-test, full overwrite, extended self-test again.

## Safety

- Repair and burn-in only run on spinning drives that are **not assigned** in Unraid (array, parity, pool, boot or
  flash), **not mounted** and not in use, and only after you type the drive's serial number. To repair a failed
  array disk, unassign it first. The check is repeated right before every write.
- USB-connected drives can only be checked: many USB bridges don't pass sector commands through.
- A full overwrite erases the drive. Copy off anything you need first.
- Unraid's spin-down aborts extended self-tests ("Aborted by host"); while a test runs the plugin reads one block a
  minute so the drive isn't spun down, and restarts a test that was aborted anyway (up to 3 times).

Reports (JSON and the full log) are kept on the flash drive in `/boot/config/plugins/notalwaysdead/reports`, and
the next job on the same drive compares against the last report.

## Install

From Community Applications, or **Plugins → Install Plugin** with:

```
https://raw.githubusercontent.com/f3bandit/unraid-not-always-dead/main/notalwaysdead.plg
```

Requires Unraid 7.0 or newer.

## Building

`build.sh` builds the Go program, builds a static [fio](https://github.com/axboe/fio) (Unraid doesn't ship it) and
packs `dist/notalwaysdead-<version>.txz`. fio is GPL-2.0; its license and source link are in the package under
`licenses/`.

## License

MIT for this plugin. fio is GPL-2.0, by Jens Axboe and contributors.

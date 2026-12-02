# Omron BP5360 Blood Pressure Sync Daemon

A lightweight background Go daemon that automatically syncs blood pressure and pulse readings from an Omron BP5360 (HEM-7377T1) Bluetooth Low Energy monitor directly to `forusers.com`.

---

## Architecture

```
[Omron BP5360] 
       │ (BLE via BlueZ D-Bus)
       ▼
[omron-sync daemon] (Local service on nautica)
       │ (HTTP POST JSON)
       ▼
[forusers.com/api/bp] (Datastore Kind: BloodPressureRecord)
       │
       ▼
[forusers.com/bp] (Dashboard UI with Web Components)
```

1. Sits in the background listening on BlueZ D-Bus for connection events from the paired Omron monitor (`ED:81:7D:FB:A0:F4`).
2. When you tap the Transfer button on the cuff (or finish taking a reading), BlueZ connects.
3. The daemon performs the start handshake (`0800000000100018`), reads the 16-byte record blocks from EEPROM address `0x080C`, and closes transmission (`080f000000000007`).
4. Decodes Systolic, Diastolic, Heart Rate, Timestamp, AFib/Arrhythmia flags, Movement errors, and User profile (User 1 vs. User 2).
5. POSTs the readings to `https://www.forusers.com/api/bp`. The server deduplicates entries based on timestamp and user profile.

---

## Building & Installation

Run `install.sh` to execute unit tests and compile the binary to `~/.local/bin/omron-sync`:

```bash
./install.sh
```

To enable the systemd background service:

```bash
sudo cp omron-sync.service /etc/systemd/system/omron-sync.service
sudo systemctl daemon-reload
sudo systemctl enable --now omron-sync.service
```

---

## CLI Usage & Testing

You can also run a manual sync on demand:

```bash
# Run a single sync attempt and exit
omron-sync -once

# Test against a local server during development
omron-sync -once -url "http://localhost:8080/api/bp"

# Run in foreground daemon mode with custom parameters
omron-sync -device "ED:81:7D:FB:A0:F4" -url "https://www.forusers.com/api/bp"
```

---

## Testing

Run unit tests:

```bash
go test -v ./...
```

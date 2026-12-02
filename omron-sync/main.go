package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	defaultDeviceMAC = "ED:81:7D:FB:A0:F4"
	defaultAPIURL    = "https://www.forusers.com/api/bp"
	rxCharUUID       = "49123040-aee8-11e1-a74d-0002a5d5c51b" // device notifies here
	txCharUUID       = "db5b55e0-aee7-11e1-965e-0002a5d5c51b" // we write here
	recordsAddress   = 0x080C
	recordsCount     = 100
	recordSize       = 16
	blockSize        = 0x38 // 56 bytes
)

// Record matches the API schema on forusers.com
type Record struct {
	Timestamp          time.Time `json:"timestamp"`
	Systolic           int       `json:"systolic"`
	Diastolic          int       `json:"diastolic"`
	Pulse              int       `json:"pulse"`
	User               int       `json:"user"`
	IrregularHeartbeat bool      `json:"irregular_heartbeat"`
	MovementDetected   bool      `json:"movement_detected"`
}

func extractBits(val uint64, start, end int) int {
	shift := 127 - end
	numBits := end - start + 1
	mask := uint64((1 << numBits) - 1)
	return int((val >> shift) & mask)
}

func parseRecord(b []byte) (*Record, error) {
	if len(b) != recordSize {
		return nil, fmt.Errorf("invalid record size %d", len(b))
	}
	allFF := true
	for _, v := range b {
		if v != 0xFF {
			allFF = false
			break
		}
	}
	if allFF {
		return nil, nil // empty slot
	}

	val := binary.LittleEndian.Uint64(b[:8])

	year := extractBits(val, 98, 103) + 2000
	if year < 2020 || year > 2050 {
		return nil, nil // non-record or metadata slot
	}
	month := extractBits(val, 82, 85)
	day := extractBits(val, 86, 90)
	hour := extractBits(val, 91, 95)
	minute := extractBits(val, 68, 73)
	second := extractBits(val, 74, 79)
	if second > 59 {
		second = 59
	}

	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 {
		return nil, nil // invalid date
	}

	mov := extractBits(val, 80, 80) == 1
	ihb := extractBits(val, 81, 81) == 1
	bpm := extractBits(val, 104, 111)
	dia := extractBits(val, 112, 119)
	sys := extractBits(val, 120, 127) + 25

	if sys < 60 || sys > 250 || dia < 30 || dia > 150 || bpm < 30 || bpm > 200 {
		return nil, nil // out of physiological range
	}

	user := 1
	if b[13] == 0xFF {
		user = 2
	}

	ts := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.Local)
	return &Record{
		Timestamp:          ts,
		Systolic:           sys,
		Diastolic:          dia,
		Pulse:              bpm,
		User:               user,
		IrregularHeartbeat: ihb,
		MovementDetected:   mov,
	}, nil
}

// syncMonitor connects and reads records from the Omron cuff, then uploads them
func syncMonitor(conn *dbus.Conn, deviceMAC, apiURL, apiSecret string) error {
	devPathStr := "/org/bluez/hci0/dev_" + strings.ReplaceAll(deviceMAC, ":", "_")
	devPath := dbus.ObjectPath(devPathStr)
	devObj := conn.Object("org.bluez", devPath)

	log.Printf("[Sync] Connecting to Omron monitor (%s)...", deviceMAC)

	// Wait up to 10s for ServicesResolved
	resolved := false
	for i := 0; i < 20; i++ {
		v, err := devObj.GetProperty("org.bluez.Device1.ServicesResolved")
		if err == nil && v.Value().(bool) {
			resolved = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !resolved {
		log.Printf("[Sync] ServicesResolved timed out, proceeding anyway...")
	} else {
		log.Printf("[Sync] Services resolved successfully.")
	}
	time.Sleep(200 * time.Millisecond)

	// Enumerate objects to locate RX and TX characteristics
	var om map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	err := conn.Object("org.bluez", "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&om)
	if err != nil {
		return fmt.Errorf("failed to get managed objects: %w", err)
	}

	var rxPath, txPath dbus.ObjectPath
	for path, ifaces := range om {
		if !strings.HasPrefix(string(path), devPathStr) {
			continue
		}
		if charIface, ok := ifaces["org.bluez.GattCharacteristic1"]; ok {
			uuidVal := charIface["UUID"].Value().(string)
			if strings.EqualFold(uuidVal, rxCharUUID) {
				rxPath = path
			} else if strings.EqualFold(uuidVal, txCharUUID) {
				txPath = path
			}
		}
	}

	if rxPath == "" || txPath == "" {
		return fmt.Errorf("could not find RX (%s) or TX (%s) characteristics", rxPath, txPath)
	}

	rxChan := make(chan []byte, 50)
	signals := make(chan *dbus.Signal, 50)
	conn.Signal(signals)

	rule := fmt.Sprintf("type='signal',interface='org.freedesktop.DBus.Properties',member='PropertiesChanged',path='%s'", rxPath)
	conn.BusObject().Call("org.freedesktop.DBus.AddMatch", 0, rule)
	defer conn.BusObject().Call("org.freedesktop.DBus.RemoveMatch", 0, rule)

	stopSignalPump := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopSignalPump:
				return
			case sig := <-signals:
				if sig.Path == rxPath && len(sig.Body) >= 2 {
					changedProps := sig.Body[1].(map[string]dbus.Variant)
					if valVariant, ok := changedProps["Value"]; ok {
						bytesVal := valVariant.Value().([]byte)
						select {
						case rxChan <- bytesVal:
						default:
						}
					}
				}
			}
		}
	}()
	defer close(stopSignalPump)

	rxObj := conn.Object("org.bluez", rxPath)
	txObj := conn.Object("org.bluez", txPath)

	// Start notify with retry
	var notifyErr error
	for i := 0; i < 5; i++ {
		notifyErr = rxObj.Call("org.bluez.GattCharacteristic1.StartNotify", 0).Err
		if notifyErr == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if notifyErr != nil {
		return fmt.Errorf("failed to start notify: %w", notifyErr)
	}
	defer rxObj.Call("org.bluez.GattCharacteristic1.StopNotify", 0)
	time.Sleep(200 * time.Millisecond)

	writeCmd := func(cmd []byte) error {
		var lastErr error
		for attempt := 0; attempt < 5; attempt++ {
			opts := map[string]dbus.Variant{"type": dbus.MakeVariant("command")}
			call := txObj.Call("org.bluez.GattCharacteristic1.WriteValue", 0, cmd, opts)
			if call.Err == nil {
				return nil
			}
			lastErr = call.Err
			time.Sleep(200 * time.Millisecond)
		}
		return lastErr
	}

	waitForRx := func(timeout time.Duration) ([]byte, error) {
		select {
		case data := <-rxChan:
			return data, nil
		case <-time.After(timeout):
			return nil, fmt.Errorf("timeout waiting for RX notification")
		}
	}

	// 1. Handshake: start transmission
	log.Printf("[Sync] Initiating start handshake...")
	startCmd := []byte{0x08, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x18}
	if err := writeCmd(startCmd); err != nil {
		return fmt.Errorf("failed to write start command: %w", err)
	}
	resp, err := waitForRx(4 * time.Second)
	if err != nil {
		return fmt.Errorf("no response to start command: %w", err)
	}
	log.Printf("[Sync] Handshake established (response: %x)", resp)

	// 2. Read continuous EEPROM records
	readContinuous := func(addr int, totalBytes int) ([]byte, error) {
		result := make([]byte, 0, totalBytes)
		currAddr := addr
		bytesLeft := totalBytes

		for bytesLeft > 0 {
			chunk := bytesLeft
			if chunk > blockSize {
				chunk = blockSize
			}

			cmd := []byte{
				0x08, 0x01, 0x00,
				byte(currAddr >> 8), byte(currAddr & 0xFF),
				byte(chunk), 0x00,
			}
			var crc byte
			for _, b := range cmd {
				crc ^= b
			}
			cmd = append(cmd, crc)

			if err := writeCmd(cmd); err != nil {
				return nil, fmt.Errorf("error writing read cmd: %w", err)
			}

			rx, err := waitForRx(3 * time.Second)
			if err != nil {
				return nil, fmt.Errorf("timeout reading at 0x%04X: %w", currAddr, err)
			}
			if len(rx) < 7 {
				return nil, fmt.Errorf("short response: %x", rx)
			}

			dataLen := int(rx[5])
			if dataLen > len(rx)-8 {
				// Reached unwritten EEPROM boundary
				log.Printf("[Sync] Reached end of records at address 0x%04X", currAddr)
				break
			}

			data := rx[6 : 6+dataLen]
			result = append(result, data...)

			currAddr += chunk
			bytesLeft -= chunk
		}
		return result, nil
	}

	log.Printf("[Sync] Reading records from EEPROM...")
	rawRecords, err := readContinuous(recordsAddress, recordsCount*recordSize)
	if err != nil {
		return fmt.Errorf("failed to read records: %w", err)
	}
	log.Printf("[Sync] Read %d bytes of record data.", len(rawRecords))

	// 3. Handshake: end transmission
	endCmd := []byte{0x08, 0x0F, 0x00, 0x00, 0x00, 0x00, 0x00, 0x07}
	_ = writeCmd(endCmd)
	_, _ = waitForRx(1 * time.Second)

	// 4. Parse records
	var parsedRecords []Record
	for i := 0; i < len(rawRecords); i += recordSize {
		if i+recordSize > len(rawRecords) {
			break
		}
		chunk := rawRecords[i : i+recordSize]
		rec, err := parseRecord(chunk)
		if err != nil || rec == nil {
			continue
		}
		parsedRecords = append(parsedRecords, *rec)
	}

	log.Printf("[Sync] Parsed %d valid blood pressure records.", len(parsedRecords))
	if len(parsedRecords) == 0 {
		return nil
	}

	// 5. Upload to forusers.com
	log.Printf("[Sync] Uploading %d records to %s...", len(parsedRecords), apiURL)
	payload, err := json.Marshal(map[string]interface{}{
		"readings": parsedRecords,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal records: %w", err)
	}

	httpReq, err := http.NewRequest(http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("failed to create HTTP request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiSecret != "" {
		httpReq.Header.Set("X-BP-Secret", apiSecret)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("failed to post to %s: %w", apiURL, err)
	}
	defer httpResp.Body.Close()

	respBody, _ := io.ReadAll(httpResp.Body)
	if httpResp.StatusCode != http.StatusOK {
		return fmt.Errorf("API returned HTTP %d: %s", httpResp.StatusCode, string(respBody))
	}

	log.Printf("[Sync] Successfully uploaded records! Server response: %s", string(respBody))
	return nil
}

func main() {
	deviceMAC := flag.String("device", defaultDeviceMAC, "Bluetooth MAC address of the Omron monitor")
	apiURL := flag.String("url", defaultAPIURL, "Target API endpoint for blood pressure records")
	apiSecret := flag.String("secret", "", "Optional secret token for API authentication")
	once := flag.Bool("once", false, "Perform a single sync attempt and exit immediately")
	flag.Parse()

	if envSecret := os.Getenv("BP_API_SECRET"); envSecret != "" && *apiSecret == "" {
		*apiSecret = envSecret
	}
	if envURL := os.Getenv("BP_API_URL"); envURL != "" && *apiURL == defaultAPIURL {
		*apiURL = envURL
	}

	log.Println("Starting Omron Blood Pressure Sync Service...")
	log.Printf("Target Device: %s", *deviceMAC)
	log.Printf("Destination:   %s", *apiURL)

	conn, err := dbus.SystemBus()
	if err != nil {
		log.Fatalf("Failed to connect to system D-Bus: %v", err)
	}
	defer conn.Close()

	if *once {
		log.Println("Running in single-sync mode...")
		if err := syncMonitor(conn, *deviceMAC, *apiURL, *apiSecret); err != nil {
			log.Fatalf("Single sync failed: %v", err)
		}
		log.Println("Single sync completed successfully.")
		return
	}

	// Daemon mode: listen for Bluetooth device connection events
	log.Println("Running in daemon mode. Waiting for Omron monitor connections...")

	devPathStr := "/org/bluez/hci0/dev_" + strings.ReplaceAll(*deviceMAC, ":", "_")
	devPath := dbus.ObjectPath(devPathStr)

	// Subscribe to PropertiesChanged on the device
	signals := make(chan *dbus.Signal, 20)
	conn.Signal(signals)

	rule := fmt.Sprintf("type='signal',interface='org.freedesktop.DBus.Properties',member='PropertiesChanged',path='%s'", devPath)
	conn.BusObject().Call("org.freedesktop.DBus.AddMatch", 0, rule)

	var syncMutex sync.Mutex
	var lastSyncTime time.Time

	triggerSync := func(reason string) {
		syncMutex.Lock()
		defer syncMutex.Unlock()

		// Debounce: don't sync twice within 8 seconds
		if time.Since(lastSyncTime) < 8*time.Second {
			return
		}
		lastSyncTime = time.Now()

		log.Printf("[Daemon] Omron connection detected (%s). Starting sync...", reason)
		if err := syncMonitor(conn, *deviceMAC, *apiURL, *apiSecret); err != nil {
			log.Printf("[Daemon] Sync error: %v", err)
		} else {
			log.Printf("[Daemon] Sync finished successfully.")
		}
	}

	// Check if already connected on startup
	devObj := conn.Object("org.bluez", devPath)
	if v, err := devObj.GetProperty("org.bluez.Device1.Connected"); err == nil && v.Value().(bool) {
		go triggerSync("already connected on startup")
	}

	// Trap SIGINT and SIGTERM for graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	for {
		select {
		case <-sigChan:
			log.Println("Shutting down Omron Blood Pressure Sync Service...")
			return
		case sig := <-signals:
			if sig.Path == devPath && len(sig.Body) >= 2 {
				changedProps := sig.Body[1].(map[string]dbus.Variant)
				if val, ok := changedProps["Connected"]; ok && val.Value().(bool) {
					go triggerSync("Connected: true signal")
				}
			}
		}
	}
}

package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// NTP epoch is Jan 1, 1900, Unix epoch is Jan 1, 1970
	ntpEpochOffset = 2208988800
	ntpPort        = 123
)

// GPSStatus represents the current GPS status for API responses
type GPSStatus struct {
	Connected     bool            `json:"connected"`
	TimeSynced    bool            `json:"time_synced"`
	LastUpdate    time.Time       `json:"last_update"`
	CurrentTime   time.Time       `json:"current_time"`
	Latitude      float64         `json:"latitude"`
	Longitude     float64         `json:"longitude"`
	LatitudeDir   string          `json:"latitude_dir"`
	LongitudeDir  string          `json:"longitude_dir"`
	FixQuality    int             `json:"fix_quality"`
	NumSatellites int             `json:"num_satellites"`
	Altitude      float64         `json:"altitude_meters"`
	Speed         float64         `json:"speed_knots"`
	Course        float64         `json:"course_degrees"`
	Satellites    []SatelliteInfo `json:"satellites"`
	LastSentence  string          `json:"last_sentence"`
}

// NTPPacket represents an NTP protocol packet
type NTPPacket struct {
	Settings       uint8
	Stratum        uint8
	Poll           int8
	Precision      int8
	RootDelay      uint32
	RootDispersion uint32
	ReferenceID    uint32
	RefTimeSec     uint32
	RefTimeFrac    uint32
	OrigTimeSec    uint32
	OrigTimeFrac   uint32
	RxTimeSec      uint32
	RxTimeFrac     uint32
	TxTimeSec      uint32
	TxTimeFrac     uint32
}

// GPSTime holds synchronized GPS time information
type GPSTime struct {
	mu               sync.RWMutex
	lastUpdate       time.Time
	timeAtLastSync   time.Time
	systemTimeAtSync time.Time
	valid            bool

	// GPS position data
	latitude     float64
	longitude    float64
	latitudeDir  string
	longitudeDir string

	// GPS status
	fixQuality    int
	numSatellites int
	altitude      float64
	speed         float64
	course        float64

	// Satellite details
	satellitesInView []SatelliteInfo

	// Connection status
	connected    bool
	lastSentence string
}

// SatelliteInfo holds information about individual satellites
type SatelliteInfo struct {
	PRN           int    `json:"prn"`           // Satellite PRN number
	Elevation     int    `json:"elevation"`     // Elevation in degrees (0-90)
	Azimuth       int    `json:"azimuth"`       // Azimuth in degrees (0-359)
	SNR           int    `json:"snr"`           // Signal-to-noise ratio in dB (0-99, 0 = not tracked)
	Used          bool   `json:"used"`          // Whether satellite is used in solution
	Constellation string `json:"constellation"` // Constellation name (GPS, GLONASS, Galileo, BeiDou, QZSS, etc.)
}

func (g *GPSTime) Update(gpsTime time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.timeAtLastSync = gpsTime
	g.systemTimeAtSync = time.Now()
	g.lastUpdate = time.Now()
	g.valid = true

	log.Printf("GPS time synchronized: %s", gpsTime.Format(time.RFC3339))
}

func (g *GPSTime) UpdatePosition(lat, lon float64, latDir, lonDir string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.latitude = lat
	g.longitude = lon
	g.latitudeDir = latDir
	g.longitudeDir = lonDir
}

func (g *GPSTime) UpdateStatus(fixQuality, numSats int, altitude, speed, course float64) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.fixQuality = fixQuality
	g.numSatellites = numSats
	g.altitude = altitude
	g.speed = speed
	g.course = course
}

func (g *GPSTime) UpdateSatellites(satellites []SatelliteInfo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.satellitesInView = satellites
}

func (g *GPSTime) SetConnected(connected bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.connected = connected
}

func (g *GPSTime) SetLastSentence(sentence string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lastSentence = sentence
}

func (g *GPSTime) GetTime() (time.Time, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	// Consider time invalid if no update in last 10 seconds
	if !g.valid || time.Since(g.lastUpdate) > 10*time.Second {
		return time.Time{}, false
	}

	// Calculate current GPS time based on elapsed system time
	elapsed := time.Since(g.systemTimeAtSync)
	currentGPSTime := g.timeAtLastSync.Add(elapsed)

	return currentGPSTime, true
}

func (g *GPSTime) GetStatus() GPSStatus {
	g.mu.RLock()
	defer g.mu.RUnlock()

	currentTime, valid := g.GetTime()

	// Convert to decimal degrees
	latDD := g.latitude
	lonDD := g.longitude

	if g.latitudeDir == "S" {
		latDD = -latDD
	}
	if g.longitudeDir == "W" {
		lonDD = -lonDD
	}

	// Copy satellites slice
	satellites := make([]SatelliteInfo, len(g.satellitesInView))
	copy(satellites, g.satellitesInView)

	return GPSStatus{
		Connected:     g.connected,
		TimeSynced:    valid,
		LastUpdate:    g.lastUpdate,
		CurrentTime:   currentTime,
		Latitude:      latDD,
		Longitude:     lonDD,
		LatitudeDir:   g.latitudeDir,
		LongitudeDir:  g.longitudeDir,
		FixQuality:    g.fixQuality,
		NumSatellites: g.numSatellites,
		Altitude:      g.altitude,
		Speed:         g.speed,
		Course:        g.course,
		Satellites:    satellites,
		LastSentence:  g.lastSentence,
	}
}

var gpsTime = &GPSTime{}

// Satellite tracking state
var (
	satellitesMu    sync.RWMutex
	satellitesMap   = make(map[int]*SatelliteInfo) // PRN -> SatelliteInfo
	satellitesUsed  = make(map[int]bool)           // PRN -> Used in solution
	lastGSASystemID int                            // Track last GSA system ID to detect new cycle
)

// Date tracking for GPS receivers that separate date and time
var (
	lastKnownDateMu sync.RWMutex
	lastKnownDate   time.Time // Stores last valid date from RMC or system date
)

func main() {
	// Get GPS TCP address from environment
	gpsHost := os.Getenv("GPS_HOST")
	if gpsHost == "" {
		gpsHost = "localhost"
	}

	gpsPortStr := os.Getenv("GPS_PORT")
	if gpsPortStr == "" {
		gpsPortStr = "2947" // Default GPSD port
	}

	gpsAddr := fmt.Sprintf("%s:%s", gpsHost, gpsPortStr)

	// Get HTTP port from environment
	httpPortStr := os.Getenv("HTTP_PORT")
	if httpPortStr == "" {
		httpPortStr = "80"
	}

	log.Printf("Starting GPS NTP Server")
	log.Printf("GPS source: %s", gpsAddr)
	log.Printf("NTP server listening on port %d", ntpPort)
	log.Printf("HTTP server listening on port %s", httpPortStr)

	// Start GPS reader goroutine
	go gpsReader(gpsAddr)

	// Start HTTP server goroutine
	go startHTTPServer(httpPortStr)

	// Start NTP server (blocking)
	if err := startNTPServer(); err != nil {
		log.Fatalf("Failed to start NTP server: %v", err)
	}
}

func gpsReader(addr string) {
	for {
		log.Printf("Connecting to GPS at %s...", addr)

		// Set connection timeout to 5 seconds
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			log.Printf("Failed to connect to GPS: %v. Retrying in 5s...", err)
			gpsTime.SetConnected(false)
			time.Sleep(5 * time.Second)
			continue
		}

		log.Printf("Connected to GPS source")

		// Send newline to trigger NMEA output from some GPS servers
		// Some GPS servers (like gpsd) need a newline to start sending data
		_, err = conn.Write([]byte("\n"))
		if err != nil {
			log.Printf("Warning: Failed to send initial newline to GPS: %v", err)
			// Continue anyway - not all GPS servers need this
		}

		gpsTime.SetConnected(true)

		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			line := scanner.Text()

			// Process NMEA sentences
			if strings.HasPrefix(line, "$") {
				gpsTime.SetLastSentence(line)
				processNMEA(line)
			}
		}

		if err := scanner.Err(); err != nil {
			log.Printf("GPS connection error: %v", err)
		}

		conn.Close()
		gpsTime.SetConnected(false)
		log.Printf("GPS connection closed. Reconnecting in 5s...")
		time.Sleep(5 * time.Second)
	}
}

func processNMEA(sentence string) {
	// Process GPRMC for time and basic position
	if strings.HasPrefix(sentence, "$GPRMC") || strings.HasPrefix(sentence, "$GNRMC") {
		processGPRMC(sentence)
	}

	// Process GPGGA for detailed position and satellite info
	if strings.HasPrefix(sentence, "$GPGGA") || strings.HasPrefix(sentence, "$GNGGA") {
		processGPGGA(sentence)
	}

	// Process GNGLL for position and time (no date)
	if strings.HasPrefix(sentence, "$GPGLL") || strings.HasPrefix(sentence, "$GNGLL") {
		processGNGLL(sentence)
	}

	// Process GPGSV for satellites in view
	if strings.HasPrefix(sentence, "$GPGSV") || strings.HasPrefix(sentence, "$GLGSV") ||
		strings.HasPrefix(sentence, "$GAGSV") || strings.HasPrefix(sentence, "$GBGSV") ||
		strings.HasPrefix(sentence, "$GNGSV") {
		processGPGSV(sentence)
	}

	// Process GPGSA for satellites used in solution
	if strings.HasPrefix(sentence, "$GPGSA") || strings.HasPrefix(sentence, "$GLGSA") ||
		strings.HasPrefix(sentence, "$GAGSA") || strings.HasPrefix(sentence, "$GBGSA") ||
		strings.HasPrefix(sentence, "$GNGSA") {
		processGPGSA(sentence)
	}
}

func processGPRMC(sentence string) {
	// Parse GPRMC sentence
	// Format: $GPRMC,hhmmss.ss,A,ddmm.mm,N,dddmm.mm,E,speed,course,ddmmyy,,,A*hh
	parts := strings.Split(sentence, ",")
	if len(parts) < 10 {
		return
	}

	status := parts[2]
	if status != "A" { // A = Active (valid), V = Void (invalid)
		return
	}

	timeStr := parts[1] // hhmmss.ss
	dateStr := parts[9] // ddmmyy

	if len(timeStr) < 6 || len(dateStr) < 6 {
		return
	}

	// Parse time
	hour, _ := strconv.Atoi(timeStr[0:2])
	minute, _ := strconv.Atoi(timeStr[2:4])
	second, _ := strconv.Atoi(timeStr[4:6])

	// Parse fractional seconds if present
	var nanosec int
	if len(timeStr) > 7 && timeStr[6] == '.' {
		fracStr := timeStr[7:]
		if frac, err := strconv.ParseFloat("0."+fracStr, 64); err == nil {
			nanosec = int(frac * 1e9)
		}
	}

	// Parse date
	day, _ := strconv.Atoi(dateStr[0:2])
	month, _ := strconv.Atoi(dateStr[2:4])
	year, _ := strconv.Atoi(dateStr[4:6])
	year += 2000 // Convert 2-digit year to 4-digit

	// Create UTC time
	gpsTimeValue := time.Date(year, time.Month(month), day, hour, minute, second, nanosec, time.UTC)

	// Save the date for use by other sentences that don't include it
	lastKnownDateMu.Lock()
	lastKnownDate = time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	lastKnownDateMu.Unlock()

	// Update global GPS time
	gpsTime.Update(gpsTimeValue)

	// Parse position
	if len(parts) > 6 {
		lat := parseCoordinate(parts[3])
		latDir := parts[4]
		lon := parseCoordinate(parts[5])
		lonDir := parts[6]
		gpsTime.UpdatePosition(lat, lon, latDir, lonDir)
	}

	// Parse speed and course
	var speed, course float64
	if len(parts) > 7 && parts[7] != "" {
		speed, _ = strconv.ParseFloat(parts[7], 64)
	}
	if len(parts) > 8 && parts[8] != "" {
		course, _ = strconv.ParseFloat(parts[8], 64)
	}

	gpsTime.UpdateStatus(0, 0, 0, speed, course)
}

func processGPGGA(sentence string) {
	// Parse GPGGA sentence
	// Format: $GPGGA,hhmmss.ss,ddmm.mm,N,dddmm.mm,E,quality,numSV,hdop,alt,M,geoid,M,,*hh
	parts := strings.Split(sentence, ",")
	if len(parts) < 15 {
		return
	}

	fixQuality, _ := strconv.Atoi(parts[6])
	numSats, _ := strconv.Atoi(parts[7])
	altitude, _ := strconv.ParseFloat(parts[9], 64)

	// Parse position if not already set by GPRMC
	if len(parts) > 5 {
		lat := parseCoordinate(parts[2])
		latDir := parts[3]
		lon := parseCoordinate(parts[4])
		lonDir := parts[5]
		gpsTime.UpdatePosition(lat, lon, latDir, lonDir)
	}

	gpsTime.UpdateStatus(fixQuality, numSats, altitude, 0, 0)

	// If we have a time in this sentence and a saved date, update GPS time
	timeStr := parts[1]
	if len(timeStr) >= 6 && fixQuality > 0 {
		lastKnownDateMu.RLock()
		savedDate := lastKnownDate
		lastKnownDateMu.RUnlock()

		// If no saved date yet, use system date as fallback
		if savedDate.IsZero() {
			now := time.Now().UTC()
			savedDate = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

			lastKnownDateMu.Lock()
			lastKnownDate = savedDate
			lastKnownDateMu.Unlock()
		}

		// Parse time
		hour, _ := strconv.Atoi(timeStr[0:2])
		minute, _ := strconv.Atoi(timeStr[2:4])
		second, _ := strconv.Atoi(timeStr[4:6])

		// Parse fractional seconds if present
		var nanosec int
		if len(timeStr) > 7 && timeStr[6] == '.' {
			fracStr := timeStr[7:]
			if frac, err := strconv.ParseFloat("0."+fracStr, 64); err == nil {
				nanosec = int(frac * 1e9)
			}
		}

		// Combine saved date with current time
		gpsTimeValue := time.Date(savedDate.Year(), savedDate.Month(), savedDate.Day(),
			hour, minute, second, nanosec, time.UTC)

		gpsTime.Update(gpsTimeValue)
	}
}

func parseCoordinate(coord string) float64 {
	if coord == "" {
		return 0
	}

	// NMEA format: ddmm.mmmm or dddmm.mmmm
	var degrees, minutes float64

	// Find decimal point
	dotIndex := strings.Index(coord, ".")
	if dotIndex == -1 {
		return 0
	}

	// Determine if latitude (2 digits) or longitude (3 digits)
	var degDigits int
	if dotIndex == 4 { // latitude: ddmm.mmmm
		degDigits = 2
	} else if dotIndex == 5 { // longitude: dddmm.mmmm
		degDigits = 3
	} else {
		return 0
	}

	degrees, _ = strconv.ParseFloat(coord[0:degDigits], 64)
	minutes, _ = strconv.ParseFloat(coord[degDigits:], 64)

	// Convert to decimal degrees
	return degrees + minutes/60.0
}

func processGNGLL(sentence string) {
	// Parse GNGLL sentence
	// Format: $GNGLL,ddmm.mm,N,dddmm.mm,E,hhmmss.ss,A,A*hh
	// Example: $GNGLL,3723.2475,N,12158.3416,W,161229.487,A,A*41
	parts := strings.Split(sentence, ",")
	if len(parts) < 7 {
		return
	}

	// Check status - field 6 should be 'A' for valid
	status := parts[6]
	if status != "A" {
		return
	}

	// Parse position
	lat := parseCoordinate(parts[1])
	latDir := parts[2]
	lon := parseCoordinate(parts[3])
	lonDir := parts[4]
	gpsTime.UpdatePosition(lat, lon, latDir, lonDir)

	// Parse time (field 5)
	timeStr := parts[5]
	if len(timeStr) < 6 {
		return
	}

	// Get saved date or use system date
	lastKnownDateMu.RLock()
	savedDate := lastKnownDate
	lastKnownDateMu.RUnlock()

	// If no saved date yet, use system date as fallback
	if savedDate.IsZero() {
		now := time.Now().UTC()
		savedDate = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

		lastKnownDateMu.Lock()
		lastKnownDate = savedDate
		lastKnownDateMu.Unlock()

		log.Printf("GNGLL: No date from RMC yet, using system date: %s", savedDate.Format("2006-01-02"))
	}

	// Parse time
	hour, _ := strconv.Atoi(timeStr[0:2])
	minute, _ := strconv.Atoi(timeStr[2:4])
	second, _ := strconv.Atoi(timeStr[4:6])

	// Parse fractional seconds if present
	var nanosec int
	if len(timeStr) > 7 && timeStr[6] == '.' {
		fracStr := timeStr[7:]
		if frac, err := strconv.ParseFloat("0."+fracStr, 64); err == nil {
			nanosec = int(frac * 1e9)
		}
	}

	// Combine saved date with current time
	gpsTimeValue := time.Date(savedDate.Year(), savedDate.Month(), savedDate.Day(),
		hour, minute, second, nanosec, time.UTC)

	gpsTime.Update(gpsTimeValue)
}

func processGPGSV(sentence string) {
	// Parse GPGSV sentence
	// Format: $GPGSV,numMsg,msgNum,numSV,prn,elv,az,snr,...*hh
	// Example: $GPGSV,3,1,12,01,45,123,42,02,30,220,38,03,15,045,35,04,60,310,45*7D
	parts := strings.Split(sentence, ",")
	if len(parts) < 4 {
		return
	}

	numMessages, _ := strconv.Atoi(parts[1])
	messageNum, _ := strconv.Atoi(parts[2])
	// parts[3] is total number of satellites in view

	// Determine constellation from sentence type
	constellation := getConstellation(sentence)

	// Each satellite takes 4 fields: PRN, elevation, azimuth, SNR
	// Starting at index 4
	satellitesMu.Lock()
	defer satellitesMu.Unlock()

	for i := 4; i+3 < len(parts); i += 4 {
		prnStr := parts[i]
		elvStr := parts[i+1]
		azStr := parts[i+2]
		snrStr := strings.TrimSuffix(parts[i+3], "*") // Remove checksum if present
		snrStr = strings.Split(snrStr, "*")[0]        // Remove everything after *

		if prnStr == "" {
			continue
		}

		prn, err := strconv.Atoi(prnStr)
		if err != nil {
			continue
		}

		elv, _ := strconv.Atoi(elvStr)
		az, _ := strconv.Atoi(azStr)
		snr, _ := strconv.Atoi(snrStr)

		// Check if this satellite is marked as used
		used := satellitesUsed[prn]

		satellitesMap[prn] = &SatelliteInfo{
			PRN:           prn,
			Elevation:     elv,
			Azimuth:       az,
			SNR:           snr,
			Used:          used,
			Constellation: constellation,
		}
	}

	// If this is the last message in the sequence, update the global list
	if messageNum == numMessages {
		satellites := make([]SatelliteInfo, 0, len(satellitesMap))
		for _, sat := range satellitesMap {
			satellites = append(satellites, *sat)
		}

		// Sort by PRN for consistent output
		sortSatellites(satellites)

		gpsTime.UpdateSatellites(satellites)
	}
}

func processGPGSA(sentence string) {
	// Parse GPGSA sentence
	// Format: $GPGSA,mode,fixType,prn1,prn2,...,prn12,pdop,hdop,vdop,systemID*hh
	// Example: $GPGSA,A,3,01,02,03,04,05,06,07,08,09,10,11,12,1.0,0.5,0.8,1*3D
	// System ID: 1=GPS, 2=GLONASS, 3=Galileo, 4=BeiDou, 5=QZSS
	// Note: Modern GNSS receivers send multiple GSA sentences, one per constellation
	parts := strings.Split(sentence, ",")
	if len(parts) < 18 {
		return
	}

	satellitesMu.Lock()
	defer satellitesMu.Unlock()

	// Extract system ID if present (last field before checksum in NMEA 4.10+)
	systemID := 0
	if len(parts) > 17 {
		// Remove checksum if present
		systemIDStr := strings.Split(parts[17], "*")[0]
		if systemIDStr != "" {
			systemID, _ = strconv.Atoi(systemIDStr)
		}
	}

	// If we see system ID 1 (GPS), it's typically the first in the cycle
	// Reset the used satellites map to start fresh
	if systemID == 1 || (systemID != 0 && systemID < lastGSASystemID) {
		satellitesUsed = make(map[int]bool)
	}
	lastGSASystemID = systemID

	// PRNs of satellites used are in fields 3-14 (indices 2-13)
	for i := 2; i < 14 && i < len(parts); i++ {
		if parts[i] == "" {
			continue
		}

		prn, err := strconv.Atoi(parts[i])
		if err != nil {
			continue
		}

		satellitesUsed[prn] = true

		// Update the satellite info if it exists
		if sat, ok := satellitesMap[prn]; ok {
			sat.Used = true
		}
	}
}

// sortSatellites sorts satellites by PRN number
func sortSatellites(satellites []SatelliteInfo) {
	// Simple bubble sort for small arrays
	n := len(satellites)
	for i := 0; i < n-1; i++ {
		for j := 0; j < n-i-1; j++ {
			if satellites[j].PRN > satellites[j+1].PRN {
				satellites[j], satellites[j+1] = satellites[j+1], satellites[j]
			}
		}
	}
}

// getConstellation determines the satellite constellation from the sentence talker ID
func getConstellation(sentence string) string {
	if len(sentence) < 3 {
		return "Unknown"
	}

	// Extract talker ID (first 2 characters after $)
	talkerID := sentence[1:3]

	switch talkerID {
	case "GP":
		return "GPS"
	case "GL":
		return "GLONASS"
	case "GA":
		return "Galileo"
	case "GB":
		return "BeiDou"
	case "GQ":
		return "QZSS"
	case "GN":
		// GN is multi-GNSS, need to determine from PRN range
		// This will be handled in the calling function
		return "GNSS"
	default:
		return "Unknown"
	}
}

func startNTPServer() error {
	addr := net.UDPAddr{
		Port: ntpPort,
		IP:   net.ParseIP("0.0.0.0"),
	}

	conn, err := net.ListenUDP("udp", &addr)
	if err != nil {
		return fmt.Errorf("failed to listen on UDP port %d: %v", ntpPort, err)
	}
	defer conn.Close()

	log.Printf("NTP server listening on UDP port %d", ntpPort)

	buf := make([]byte, 48)

	for {
		n, remoteAddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("Error reading from UDP: %v", err)
			continue
		}

		if n < 48 {
			continue // Invalid NTP packet
		}

		go handleNTPRequest(conn, remoteAddr, buf[:n])
	}
}

func handleNTPRequest(conn *net.UDPConn, addr *net.UDPAddr, reqData []byte) {
	// Parse client request to get version
	clientVersion := (reqData[0] >> 3) & 0x07

	// Get current GPS time
	currentTime, valid := gpsTime.GetTime()

	// If GPS is not valid, fall back to system time
	if !valid {
		currentTime = time.Now().UTC()
	}

	var response NTPPacket

	// Construct response settings: LI=0, VN=(client version), Mode=4 (server)
	response.Settings = (clientVersion << 3) | 0x04

	if valid {
		response.Stratum = 1              // Primary reference (GPS)
		response.ReferenceID = 0x47505300 // "GPS\0"
	} else {
		response.Stratum = 16             // Unsynchronized
		response.ReferenceID = 0x494e4954 // "INIT"
	}

	response.Poll = int8(reqData[2]) // Echo client's poll interval
	response.Precision = -20         // ~1 microsecond precision
	response.RootDelay = 0
	response.RootDispersion = 100 // 100 * 2^-16 seconds (~1.5 ms)

	// Set reference timestamp (last time we synchronized)
	refTime := currentTime
	response.RefTimeSec = uint32(refTime.Unix() + ntpEpochOffset)
	response.RefTimeFrac = uint32(float64(refTime.Nanosecond()) / 1e9 * 0x100000000)

	// Copy originate timestamp from request's transmit timestamp (T1)
	// This is what the client sent as its transmit time
	response.OrigTimeSec = binary.BigEndian.Uint32(reqData[40:44])
	response.OrigTimeFrac = binary.BigEndian.Uint32(reqData[44:48])

	// Set receive timestamp (T2 - when we received the request)
	// IMPORTANT: Use the same time source (GPS or system) for both T2 and T3
	// to prevent "clock ticked backwards" errors
	rxTime := currentTime
	response.RxTimeSec = uint32(rxTime.Unix() + ntpEpochOffset)
	response.RxTimeFrac = uint32(float64(rxTime.Nanosecond()) / 1e9 * 0x100000000)

	// Set transmit timestamp (T3 - when we send the response)
	// Use the same time source as T2, but add a small processing delay
	txTime := currentTime.Add(100 * time.Microsecond) // Add processing time
	response.TxTimeSec = uint32(txTime.Unix() + ntpEpochOffset)
	response.TxTimeFrac = uint32(float64(txTime.Nanosecond()) / 1e9 * 0x100000000)

	// Serialize response
	responseData := make([]byte, 48)
	responseData[0] = response.Settings
	responseData[1] = response.Stratum
	responseData[2] = byte(response.Poll)
	responseData[3] = byte(response.Precision)

	binary.BigEndian.PutUint32(responseData[4:8], response.RootDelay)
	binary.BigEndian.PutUint32(responseData[8:12], response.RootDispersion)
	binary.BigEndian.PutUint32(responseData[12:16], response.ReferenceID)

	binary.BigEndian.PutUint32(responseData[16:20], response.RefTimeSec)
	binary.BigEndian.PutUint32(responseData[20:24], response.RefTimeFrac)
	binary.BigEndian.PutUint32(responseData[24:28], response.OrigTimeSec)
	binary.BigEndian.PutUint32(responseData[28:32], response.OrigTimeFrac)
	binary.BigEndian.PutUint32(responseData[32:36], response.RxTimeSec)
	binary.BigEndian.PutUint32(responseData[36:40], response.RxTimeFrac)
	binary.BigEndian.PutUint32(responseData[40:44], response.TxTimeSec)
	binary.BigEndian.PutUint32(responseData[44:48], response.TxTimeFrac)

	// Send response
	_, err := conn.WriteToUDP(responseData, addr)
	if err != nil {
		log.Printf("Error sending NTP response to %s: %v", addr, err)
	}
}

// HTTP Server
func startHTTPServer(port string) {
	http.HandleFunc("/ping", handlePing)
	http.HandleFunc("/", handleStatus)
	http.HandleFunc("/gps", handleGPS)

	addr := ":" + port
	log.Printf("HTTP server starting on %s", addr)

	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("Failed to start HTTP server: %v", err)
	}
}

func handlePing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintln(w, "OK")
}

func handleGPS(w http.ResponseWriter, r *http.Request) {
	status := gpsTime.GetStatus()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	json.NewEncoder(w).Encode(status)
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	status := gpsTime.GetStatus()

	tmpl := `<!DOCTYPE html>
<html>
<head>
    <title>GPS NTP Server Status</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <meta http-equiv="refresh" content="5">
    <style>
        * {
            margin: 0;
            padding: 0;
            box-sizing: border-box;
        }
        body {
            font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Oxygen, Ubuntu, Cantarell, sans-serif;
            background: linear-gradient(135deg, #667eea 0%, #764ba2 100%);
            min-height: 100vh;
            padding: 20px;
            color: #333;
        }
        .container {
            max-width: 900px;
            margin: 0 auto;
        }
        .card {
            background: white;
            border-radius: 12px;
            padding: 30px;
            margin-bottom: 20px;
            box-shadow: 0 10px 40px rgba(0,0,0,0.1);
        }
        h1 {
            color: #667eea;
            margin-bottom: 10px;
            font-size: 2em;
        }
        .subtitle {
            color: #666;
            margin-bottom: 30px;
            font-size: 1.1em;
        }
        .status-grid {
            display: grid;
            grid-template-columns: repeat(auto-fit, minmax(250px, 1fr));
            gap: 20px;
            margin-top: 20px;
        }
        .status-item {
            padding: 20px;
            background: #f8f9fa;
            border-radius: 8px;
            border-left: 4px solid #667eea;
        }
        .status-label {
            font-size: 0.85em;
            color: #666;
            text-transform: uppercase;
            letter-spacing: 0.5px;
            margin-bottom: 8px;
        }
        .status-value {
            font-size: 1.3em;
            font-weight: 600;
            color: #333;
        }
        .status-badge {
            display: inline-block;
            padding: 6px 16px;
            border-radius: 20px;
            font-size: 0.9em;
            font-weight: 600;
            text-transform: uppercase;
        }
        .badge-success {
            background: #d4edda;
            color: #155724;
        }
        .badge-danger {
            background: #f8d7da;
            color: #721c24;
        }
        .badge-warning {
            background: #fff3cd;
            color: #856404;
        }
        .coordinates {
            font-family: 'Courier New', monospace;
            font-size: 1.1em;
            background: #f8f9fa;
            padding: 15px;
            border-radius: 6px;
            margin-top: 10px;
        }
        .section-title {
            font-size: 1.3em;
            color: #667eea;
            margin-top: 30px;
            margin-bottom: 15px;
            padding-bottom: 10px;
            border-bottom: 2px solid #e9ecef;
        }
        .ntp-info {
            background: #e7f3ff;
            border-left-color: #2196F3;
        }
        .gps-info {
            background: #e8f5e9;
            border-left-color: #4CAF50;
        }
        .time-info {
            background: #fff3e0;
            border-left-color: #FF9800;
        }
        .footer {
            text-align: center;
            color: white;
            margin-top: 30px;
            opacity: 0.8;
        }
        .auto-refresh {
            font-size: 0.9em;
            color: #666;
            text-align: center;
            margin-top: 20px;
        }
        @media (max-width: 768px) {
            .status-grid {
                grid-template-columns: 1fr;
            }
            h1 {
                font-size: 1.5em;
            }
        }
    </style>
</head>
<body>
    <div class="container">
        <div class="card">
            <h1>📡 GPS NTP Server</h1>
            <div class="subtitle">Real-time GPS Time Synchronization Status</div>
            
            <div class="status-grid">
                <div class="status-item ntp-info">
                    <div class="status-label">NTP Status</div>
                    <div class="status-value">
                        {{if .TimeSynced}}
                            <span class="status-badge badge-success">✓ Synchronized</span>
                        {{else}}
                            <span class="status-badge badge-danger">✗ Not Synced</span>
                        {{end}}
                    </div>
                </div>
                
                <div class="status-item gps-info">
                    <div class="status-label">GPS Connection</div>
                    <div class="status-value">
                        {{if .Connected}}
                            <span class="status-badge badge-success">✓ Connected</span>
                        {{else}}
                            <span class="status-badge badge-danger">✗ Disconnected</span>
                        {{end}}
                    </div>
                </div>
                
                <div class="status-item time-info">
                    <div class="status-label">Satellites</div>
                    <div class="status-value">{{.NumSatellites}}</div>
                </div>
                
                <div class="status-item">
                    <div class="status-label">Fix Quality</div>
                    <div class="status-value">
                        {{if eq .FixQuality 0}}
                            <span class="status-badge badge-danger">Invalid</span>
                        {{else if eq .FixQuality 1}}
                            <span class="status-badge badge-success">GPS</span>
                        {{else if eq .FixQuality 2}}
                            <span class="status-badge badge-success">DGPS</span>
                        {{else}}
                            <span class="status-badge badge-warning">Unknown</span>
                        {{end}}
                    </div>
                </div>
            </div>
            
            <div class="section-title">🕐 Time Information</div>
            <div class="status-grid">
                <div class="status-item time-info">
                    <div class="status-label">GPS Time (UTC)</div>
                    <div class="status-value">{{.CurrentTime.Format "2006-01-02 15:04:05.000"}}</div>
                </div>
                
                <div class="status-item">
                    <div class="status-label">Last Update</div>
                    <div class="status-value">{{.LastUpdate.Format "15:04:05"}}</div>
                </div>
            </div>
            
            <div class="section-title">🌍 Position Information</div>
            <div class="status-grid">
                <div class="status-item gps-info">
                    <div class="status-label">Latitude</div>
                    <div class="status-value">{{printf "%.6f" .Latitude}}° {{.LatitudeDir}}</div>
                </div>
                
                <div class="status-item gps-info">
                    <div class="status-label">Longitude</div>
                    <div class="status-value">{{printf "%.6f" .Longitude}}° {{.LongitudeDir}}</div>
                </div>
                
                <div class="status-item">
                    <div class="status-label">Altitude</div>
                    <div class="status-value">{{printf "%.1f" .Altitude}} m</div>
                </div>
                
                <div class="status-item">
                    <div class="status-label">Speed</div>
                    <div class="status-value">{{printf "%.1f" .Speed}} knots</div>
                </div>
                
                <div class="status-item">
                    <div class="status-label">Course</div>
                    <div class="status-value">{{printf "%.1f" .Course}}°</div>
                </div>
            </div>
            
            {{if .LastSentence}}
            <div class="section-title">📟 Last NMEA Sentence</div>
            <div class="coordinates">{{.LastSentence}}</div>
            {{end}}
            
            {{if .Satellites}}
            <div class="section-title">🛰️ Satellite Details ({{len .Satellites}} in view)</div>
            <div style="overflow-x: auto;">
                <table style="width: 100%; border-collapse: collapse; margin-top: 15px;">
                    <thead>
                        <tr style="background: #667eea; color: white;">
                            <th style="padding: 12px; text-align: left;">PRN</th>
                            <th style="padding: 12px; text-align: left;">Constellation</th>
                            <th style="padding: 12px; text-align: center;">Used</th>
                            <th style="padding: 12px; text-align: right;">Elevation</th>
                            <th style="padding: 12px; text-align: right;">Azimuth</th>
                            <th style="padding: 12px; text-align: right;">SNR (dB)</th>
                            <th style="padding: 12px; text-align: left;">Signal</th>
                        </tr>
                    </thead>
                    <tbody>
                        {{range .Satellites}}
                        <tr style="border-bottom: 1px solid #e9ecef; {{if .Used}}background: #e8f5e9;{{end}}">
                            <td style="padding: 10px; font-weight: 600;">{{.PRN}}</td>
                            <td style="padding: 10px;">
                                <span style="display: inline-block; padding: 3px 8px; border-radius: 4px; font-size: 0.85em; font-weight: 600; 
                                    {{if eq .Constellation "GPS"}}background: #e3f2fd; color: #1565c0;
                                    {{else if eq .Constellation "GLONASS"}}background: #f3e5f5; color: #6a1b9a;
                                    {{else if eq .Constellation "Galileo"}}background: #e8f5e9; color: #2e7d32;
                                    {{else if eq .Constellation "BeiDou"}}background: #fff3e0; color: #e65100;
                                    {{else if eq .Constellation "QZSS"}}background: #fce4ec; color: #c2185b;
                                    {{else}}background: #f5f5f5; color: #616161;{{end}}">
                                    {{.Constellation}}
                                </span>
                            </td>
                            <td style="padding: 10px; text-align: center;">
                                {{if .Used}}
                                    <span style="color: #4CAF50; font-weight: bold;">✓</span>
                                {{else}}
                                    <span style="color: #999;">-</span>
                                {{end}}
                            </td>
                            <td style="padding: 10px; text-align: right;">{{.Elevation}}°</td>
                            <td style="padding: 10px; text-align: right;">{{.Azimuth}}°</td>
                            <td style="padding: 10px; text-align: right; font-weight: 600;">{{.SNR}}</td>
                            <td style="padding: 10px;">
                                <div style="background: #e9ecef; height: 8px; border-radius: 4px; overflow: hidden;">
                                    {{$width := 0}}
                                    {{if gt .SNR 0}}
                                        {{$width = .SNR}}
                                    {{end}}
                                    <div style="background: {{if ge .SNR 40}}#4CAF50{{else if ge .SNR 30}}#FF9800{{else}}#f44336{{end}}; height: 100%; width: {{$width}}%; transition: width 0.3s;"></div>
                                </div>
                            </td>
                        </tr>
                        {{end}}
                    </tbody>
                </table>
            </div>
            <div style="margin-top: 15px; font-size: 0.9em; color: #666;">
                <strong>Signal Strength:</strong> 
                <span style="color: #4CAF50;">■</span> Strong (≥40 dB) | 
                <span style="color: #FF9800;">■</span> Medium (30-39 dB) | 
                <span style="color: #f44336;">■</span> Weak (&lt;30 dB)<br>
                <strong>Constellation:</strong>
                <span style="background: #e3f2fd; color: #1565c0; padding: 2px 6px; border-radius: 3px; margin: 2px;">GPS</span>
                <span style="background: #f3e5f5; color: #6a1b9a; padding: 2px 6px; border-radius: 3px; margin: 2px;">GLONASS</span>
                <span style="background: #e8f5e9; color: #2e7d32; padding: 2px 6px; border-radius: 3px; margin: 2px;">Galileo</span>
                <span style="background: #fff3e0; color: #e65100; padding: 2px 6px; border-radius: 3px; margin: 2px;">BeiDou</span>
                <span style="background: #fce4ec; color: #c2185b; padding: 2px 6px; border-radius: 3px; margin: 2px;">QZSS</span><br>
                <span style="background: #e8f5e9; padding: 2px 6px; border-radius: 3px; margin-top: 5px; display: inline-block;">Green row = Used in position fix</span>
            </div>
            {{end}}
            
            <div class="auto-refresh">🔄 Auto-refresh every 5 seconds</div>
        </div>
        
        <div class="footer">
            <p>GPS NTP Server • View JSON: <a href="/gps" style="color: white; text-decoration: underline;">/gps</a> • Health Check: <a href="/ping" style="color: white; text-decoration: underline;">/ping</a></p>
        </div>
    </div>
</body>
</html>`

	t, err := template.New("status").Parse(tmpl)
	if err != nil {
		http.Error(w, "Template error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t.Execute(w, status)
}

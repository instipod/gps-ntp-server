# HTTP API Reference

Complete reference for the GPS NTP Server HTTP API endpoints.

## Base URL

```
http://<host>:<port>
```

Default: `http://localhost:80`

## Endpoints

### GET /ping

Health check endpoint to verify the application is running.

**Response:**
- Status: `200 OK`
- Content-Type: `text/plain`
- Body: `OK`

**Example:**
```bash
curl http://localhost/ping
```

**Use Cases:**
- Health monitoring
- Load balancer health checks
- Kubernetes liveness probes
- Uptime monitoring services

---

### GET /

Web dashboard displaying real-time GPS and NTP server status.

**Response:**
- Status: `200 OK`
- Content-Type: `text/html; charset=utf-8`
- Body: HTML page with status dashboard

**Features:**
- Auto-refreshes every 5 seconds
- Color-coded status indicators
- Real-time GPS position on map coordinates
- NTP synchronization status
- Satellite count and fix quality
- Current GPS time (UTC)
- Speed, course, and altitude
- Last received NMEA sentence

**Example:**
```bash
# Open in browser
open http://localhost/

# Or fetch HTML
curl http://localhost/
```

**Dashboard Sections:**
1. **Connection Status**: GPS connection and NTP sync badges
2. **Time Information**: Current GPS time and last update
3. **Position Information**: Coordinates, altitude, speed, course
4. **NMEA Data**: Last sentence received from GPS

---

### GET /gps

JSON endpoint providing detailed GPS status and position information.

**Response:**
- Status: `200 OK`
- Content-Type: `application/json`

**Response Schema:**

```json
{
  "connected": boolean,
  "time_synced": boolean,
  "last_update": "RFC3339 timestamp",
  "current_time": "RFC3339 timestamp",
  "latitude": number,
  "longitude": number,
  "latitude_dir": "N" | "S",
  "longitude_dir": "E" | "W",
  "fix_quality": number,
  "num_satellites": number,
  "altitude_meters": number,
  "speed_knots": number,
  "course_degrees": number,
  "satellites": [
    {
      "prn": number,
      "elevation": number,
      "azimuth": number,
      "snr": number,
      "used": boolean
    }
  ],
  "last_sentence": "string"
}
```

**Field Descriptions:**

| Field | Type | Description |
|-------|------|-------------|
| `connected` | boolean | Whether GPS TCP connection is active |
| `time_synced` | boolean | Whether GPS time is synchronized and valid (updated within last 10 seconds) |
| `last_update` | string | ISO 8601 timestamp of last GPS data update |
| `current_time` | string | Current GPS time in UTC (calculated from last sync) |
| `latitude` | number | Latitude in decimal degrees (positive = N, negative = S) |
| `longitude` | number | Longitude in decimal degrees (positive = E, negative = W) |
| `latitude_dir` | string | Latitude direction: "N" (North) or "S" (South) |
| `longitude_dir` | string | Longitude direction: "E" (East) or "W" (West) |
| `fix_quality` | number | GPS fix quality: 0=Invalid, 1=GPS, 2=DGPS |
| `num_satellites` | number | Number of satellites in view/use |
| `altitude_meters` | number | Altitude above mean sea level in meters |
| `speed_knots` | number | Ground speed in knots |
| `course_degrees` | number | Course over ground in degrees (0-360) |
| `satellites` | array | Array of satellite information objects (see below) |
| `last_sentence` | string | Last NMEA sentence received (for debugging) |

**Satellite Object Fields:**

| Field | Type | Description |
|-------|------|-------------|
| `prn` | number | Satellite PRN (Pseudo-Random Noise) number - unique identifier for the satellite |
| `elevation` | number | Elevation angle above horizon in degrees (0-90°, where 90° is directly overhead) |
| `azimuth` | number | Azimuth angle in degrees (0-359°, where 0°/360° is North, 90° is East, 180° is South, 270° is West) |
| `snr` | number | Signal-to-Noise Ratio in decibels (dB-Hz), typically 0-99. Higher is better. 0 = not tracked/no signal |
| `used` | boolean | Whether this satellite is being used in the position/time solution |

**Signal Strength Guidelines:**
- **SNR ≥ 40 dB**: Excellent signal
- **SNR 30-39 dB**: Good signal
- **SNR 20-29 dB**: Fair signal
- **SNR < 20 dB**: Weak signal
- **SNR = 0**: No signal / not tracking

**Example Request:**
```bash
curl http://localhost/gps
```

**Example Response:**
```json
{
  "connected": true,
  "time_synced": true,
  "last_update": "2026-01-02T15:30:45.123456789Z",
  "current_time": "2026-01-02T15:30:46.234567890Z",
  "latitude": 37.774944,
  "longitude": -122.419418,
  "latitude_dir": "N",
  "longitude_dir": "W",
  "fix_quality": 1,
  "num_satellites": 8,
  "altitude_meters": 10.0,
  "speed_knots": 0.0,
  "course_degrees": 0.0,
  "satellites": [
    {
      "prn": 1,
      "elevation": 45,
      "azimuth": 123,
      "snr": 42,
      "used": true
    },
    {
      "prn": 2,
      "elevation": 30,
      "azimuth": 220,
      "snr": 38,
      "used": true
    },
    {
      "prn": 3,
      "elevation": 15,
      "azimuth": 45,
      "snr": 35,
      "used": true
    },
    {
      "prn": 7,
      "elevation": 35,
      "azimuth": 270,
      "snr": 37,
      "used": false
    }
  ],
  "last_sentence": "$GPRMC,153045.00,A,3746.494,N,12225.164,W,0.0,0.0,020126,,,A*6E"
}
```

## Rate Limiting

Currently, no rate limiting is implemented. The server will respond to all requests.

For production deployments, consider adding a reverse proxy (nginx, Caddy) for:
- Rate limiting
- SSL/TLS termination
- Request logging
- Load balancing

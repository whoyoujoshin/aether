package locshare

import (
	"fmt"
	"strconv"
	"strings"
)

// Country is a country's middle, where a country-only pin is drawn, and
// the coarse region the Validators page groups voting power by.
type Country struct {
	Code   string
	Region string
	Lat    float64
	Lon    float64
}

// countryTable is "code lat lon region" for the countries a pin can name.
// Coordinates are a geographic middle, already at two decimals. A country
// missing here can still be published from a lookup, at a coarser point.
// Region letters: N S E M F A O (see regionName).
const countryTable = `
US 39.83 -98.58 N
CA 56.13 -106.35 N
MX 23.63 -102.55 N
GT 15.78 -90.23 N
BZ 17.19 -88.50 N
HN 15.20 -86.24 N
SV 13.79 -88.90 N
NI 12.87 -85.21 N
CR 9.75 -83.75 N
PA 8.54 -80.78 N
CU 21.52 -77.78 N
DO 18.74 -70.16 N
HT 18.97 -72.29 N
JM 18.11 -77.30 N
TT 10.69 -61.22 N
BS 25.03 -77.40 N
GL 71.71 -42.60 N

BR -10.83 -52.97 S
AR -38.42 -63.62 S
CL -35.68 -71.54 S
CO 4.57 -74.30 S
PE -9.19 -75.02 S
VE 6.42 -66.59 S
EC -1.83 -78.18 S
BO -16.29 -63.59 S
PY -23.44 -58.44 S
UY -32.52 -55.77 S
GY 4.86 -58.93 S
SR 3.92 -56.03 S

GB 54.00 -2.50 E
IE 53.14 -7.69 E
FR 46.23 2.21 E
DE 51.17 10.45 E
NL 52.13 5.29 E
BE 50.50 4.47 E
LU 49.82 6.13 E
CH 46.82 8.23 E
AT 47.52 14.55 E
IT 41.87 12.57 E
ES 40.46 -3.75 E
PT 39.40 -8.22 E
SE 60.13 18.64 E
NO 60.47 8.47 E
DK 56.26 9.50 E
FI 61.92 25.75 E
IS 64.96 -19.02 E
PL 51.92 19.15 E
CZ 49.82 15.47 E
SK 48.67 19.70 E
HU 47.16 19.50 E
RO 45.94 24.97 E
BG 42.73 25.49 E
GR 39.07 21.82 E
HR 45.10 15.20 E
SI 46.15 14.99 E
RS 44.02 21.01 E
BA 43.92 17.68 E
ME 42.71 19.37 E
AL 41.15 20.17 E
MK 41.51 21.75 E
EE 58.60 25.01 E
LV 56.88 24.60 E
LT 55.17 23.88 E
UA 48.38 31.17 E
BY 53.71 27.95 E
MD 47.41 28.37 E

TR 38.96 35.24 M
CY 35.13 33.43 M
IL 31.05 34.85 M
JO 30.59 36.24 M
LB 33.85 35.86 M
SY 34.80 38.99 M
IQ 33.22 43.68 M
IR 32.43 53.69 M
SA 23.89 45.08 M
AE 23.42 53.85 M
QA 25.35 51.18 M
KW 29.31 47.48 M
BH 26.07 50.56 M
OM 21.47 55.98 M
YE 15.55 48.52 M

ZA -30.56 22.94 F
EG 26.82 30.80 F
NG 9.08 8.68 F
KE -0.02 37.91 F
MA 31.79 -7.09 F
DZ 28.03 1.66 F
TN 33.89 9.54 F
GH 7.95 -1.02 F
ET 9.15 40.49 F
TZ -6.37 34.89 F
UG 1.37 32.29 F
SN 14.50 -14.45 F
CI 7.54 -5.55 F
CM 7.37 12.35 F
AO -11.20 17.87 F
ZW -19.02 29.15 F
MZ -18.67 35.53 F
NA -22.96 18.49 F
BW -22.33 24.68 F
RW -1.94 29.87 F
SD 12.86 30.22 F
LY 26.34 17.23 F
MU -20.35 57.55 F

CN 35.86 104.20 A
JP 36.20 138.25 A
KR 35.91 127.77 A
KP 40.34 127.51 A
MN 46.86 103.85 A
TW 23.70 120.96 A
HK 22.40 114.11 A
IN 20.59 78.96 A
PK 30.38 69.35 A
BD 23.68 90.36 A
LK 7.87 80.77 A
NP 28.39 84.12 A
MM 21.91 95.96 A
TH 15.87 100.99 A
VN 14.06 108.28 A
KH 12.57 104.99 A
LA 19.86 102.50 A
MY 4.21 101.98 A
SG 1.35 103.82 A
ID -0.79 113.92 A
PH 12.88 121.77 A
KZ 48.02 66.92 A
UZ 41.38 64.59 A
TM 38.97 59.56 A
KG 41.20 74.77 A
TJ 38.86 71.28 A
AF 33.94 67.71 A

AU -25.27 133.78 O
NZ -40.90 174.89 O
PG -6.31 143.96 O
FJ -17.71 178.07 O
NC -20.90 165.62 O
PF -17.68 -149.41 O
WS -13.76 -172.10 O
SB -9.65 160.16 O
VU -15.38 166.96 O
`

var (
	countries  map[string]Country
	regionName = map[string]string{
		"N": "N. America",
		"S": "S. America",
		"E": "Europe",
		"M": "Middle East",
		"F": "Africa",
		"A": "Asia",
		"O": "Oceania",
	}
)

func init() {
	countries = map[string]Country{}
	for _, line := range strings.Split(countryTable, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 {
			panic(fmt.Sprintf("locshare: bad country line %q", line))
		}
		lat, err1 := strconv.ParseFloat(f[1], 64)
		lon, err2 := strconv.ParseFloat(f[2], 64)
		region, ok := regionName[f[3]]
		if err1 != nil || err2 != nil || !ok || !countryRe.MatchString(f[0]) {
			panic(fmt.Sprintf("locshare: bad country line %q", line))
		}
		if _, dup := countries[f[0]]; dup {
			panic(fmt.Sprintf("locshare: duplicate country %s", f[0]))
		}
		countries[f[0]] = Country{Code: f[0], Region: region, Lat: lat, Lon: lon}
	}
}

// LookupCountry is the listed middle of code, an ISO 3166-1 alpha-2 code.
func LookupCountry(code string) (Country, bool) {
	c, ok := countries[code]
	return c, ok
}

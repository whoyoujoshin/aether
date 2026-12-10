package main

import (
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang"

	"github.com/whoyoujoshin/aether/locshare"
)

// A GeoIP lookup places an opted-in account. The address is an argument
// and a return value never carries it: callers keep the place and drop
// the address. Nothing here logs.
var (
	geoDBPath string

	errGeoNotConfigured = errors.New("location lookup isn't configured")
	errNoPublicAddress  = errors.New("this request has no public address to place")
	errNoPlace          = errors.New("this connection has no country to publish")

	// geoLookup is lookupGeoIP, except in tests.
	geoLookup = lookupGeoIP
)

var geoDB struct {
	sync.Mutex
	path string
	mod  time.Time
	r    *maxminddb.Reader
}

// lookupGeoIP reads --geoip-db (a MaxMind GeoLite2-City or GeoLite2-Country
// .mmdb, or another database with the same fields). The network the
// database returns is discarded: only country, city and a point come back.
func lookupGeoIP(ip net.IP) (locshare.Geo, error) {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() {
		return locshare.Geo{}, errNoPublicAddress
	}
	db, err := openGeoDB()
	if err != nil {
		return locshare.Geo{}, err
	}
	var rec struct {
		Country struct {
			ISOCode string `maxminddb:"iso_code"`
		} `maxminddb:"country"`
		RegisteredCountry struct {
			ISOCode string `maxminddb:"iso_code"`
		} `maxminddb:"registered_country"`
		City struct {
			Names map[string]string `maxminddb:"names"`
		} `maxminddb:"city"`
		Location struct {
			Latitude  float64 `maxminddb:"latitude"`
			Longitude float64 `maxminddb:"longitude"`
		} `maxminddb:"location"`
	}
	_, ok, err := db.LookupNetwork(ip, &rec)
	if err != nil || !ok {
		return locshare.Geo{}, errNoPlace
	}
	country := rec.Country.ISOCode
	if country == "" {
		country = rec.RegisteredCountry.ISOCode
	}
	if country == "" {
		return locshare.Geo{}, errNoPlace
	}
	return locshare.Geo{
		Country: strings.ToUpper(country),
		City:    rec.City.Names["en"],
		Lat:     rec.Location.Latitude,
		Lon:     rec.Location.Longitude,
	}, nil
}

func openGeoDB() (*maxminddb.Reader, error) {
	geoDB.Lock()
	defer geoDB.Unlock()
	if geoDBPath == "" {
		return nil, errGeoNotConfigured
	}
	fi, err := os.Stat(geoDBPath)
	if err != nil {
		return nil, errGeoNotConfigured
	}
	if geoDB.r != nil && geoDB.path == geoDBPath && fi.ModTime().Equal(geoDB.mod) {
		return geoDB.r, nil
	}
	if geoDB.r != nil {
		geoDB.r.Close()
		geoDB.r = nil
	}
	r, err := maxminddb.Open(geoDBPath)
	if err != nil {
		return nil, errGeoNotConfigured
	}
	geoDB.path = geoDBPath
	geoDB.mod = fi.ModTime()
	geoDB.r = r
	return r, nil
}

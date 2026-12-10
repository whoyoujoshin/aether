package locshare

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// Geo is what a location database said about one connection: a country,
// maybe a city, and a point. The point is not stored as-is. Place rounds
// a city to two decimals and, for a country, uses the country's middle
// instead, so a country pin isn't the city the lookup returned.
type Geo struct {
	Country string
	City    string
	Lat     float64
	Lon     float64
}

// Placed is the pin that may be stored. It has no network address in it.
type Placed struct {
	Country   string
	City      string
	Region    string
	Lat       float64
	Lon       float64
	Precision string
}

// Place turns a lookup and the account's choice into a pin.
//
// Country is the default. Its point is the middle of the country, and it
// has no city. City uses the lookup's point rounded to two decimals
// (about a kilometre). A country override that isn't the lookup's country
// is published as that country only: this connection can't vouch for a
// city there. A city override replaces the name, not the point.
func Place(geo Geo, precision, countryOverride, cityOverride string) (Placed, error) {
	geo.Country = strings.ToUpper(strings.TrimSpace(geo.Country))
	if !countryRe.MatchString(geo.Country) {
		return Placed{}, errors.New("this connection has no country to publish")
	}
	if cityOverride != "" {
		cleaned, err := CleanCity(cityOverride)
		if err != nil || cleaned != cityOverride {
			return Placed{}, errors.New("city isn't in the form this request signs")
		}
	}
	switch precision {
	case PrecisionCity, PrecisionCountry:
	default:
		return Placed{}, errors.New(`precision is "city" or "country"`)
	}
	if city, err := CleanCity(geo.City); err != nil {
		geo.City = ""
	} else {
		geo.City = city
	}

	country := geo.Country
	if countryOverride != "" {
		if _, ok := LookupCountry(countryOverride); !ok {
			return Placed{}, errors.New("that country isn't one this map can place")
		}
		country = countryOverride
		if countryOverride != geo.Country {
			// The connection isn't in the country they named, so don't
			// attach a city, or the lookup's point, to it.
			precision = PrecisionCountry
			cityOverride = ""
		}
	}

	if precision == PrecisionCity && cityOverride == "" && geo.City == "" {
		precision = PrecisionCountry
	}
	if precision == PrecisionCity && geo.Lat == 0 && geo.Lon == 0 {
		precision = PrecisionCountry
	}

	known, ok := LookupCountry(country)
	region := "Other"
	if ok {
		region = known.Region
	}

	if precision == PrecisionCity {
		lat, lon := round2(geo.Lat), round2(geo.Lon)
		if offGlobe(lat, lon) {
			return Placed{}, errors.New("this connection's place is off the map")
		}
		city := cityOverride
		if city == "" {
			city = geo.City
		}
		return Placed{Country: country, City: city, Region: region, Lat: lat, Lon: lon, Precision: PrecisionCity}, nil
	}

	if ok {
		return Placed{Country: country, Region: region, Lat: known.Lat, Lon: known.Lon, Precision: PrecisionCountry}, nil
	}
	lat, lon := round0(geo.Lat), round0(geo.Lon)
	if offGlobe(lat, lon) {
		return Placed{}, errors.New("this connection's place is off the map")
	}
	return Placed{Country: country, Region: region, Lat: lat, Lon: lon, Precision: PrecisionCountry}, nil
}

func offGlobe(lat, lon float64) bool {
	return lat < -90 || lat > 90 || lon < -180 || lon > 180
}

// round2 is two decimal places, about a kilometre. The value is parsed
// back from that text so the stored number has no further digits.
func round2(x float64) float64 { return roundN(x, 2) }

// round0 is about 111 km, used only when a country has no listed middle.
func round0(x float64) float64 { return roundN(x, 0) }

func roundN(x float64, places int) float64 {
	s := strconv.FormatFloat(x, 'f', places, 64)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

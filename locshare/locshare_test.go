package locshare

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSigningBytes_SharedVectors(t *testing.T) {
	bz, err := os.ReadFile("../clients/testdata/location.json")
	require.NoError(t, err)
	var file struct {
		Vectors []struct {
			Name      string `json:"name"`
			Address   string `json:"address"`
			Action    string `json:"action"`
			Precision string `json:"precision"`
			Country   string `json:"country"`
			City      string `json:"city"`
			Timestamp int64  `json:"timestamp"`
			Nonce     string `json:"nonce"`
			Message   string `json:"message"`
		} `json:"vectors"`
	}
	require.NoError(t, json.Unmarshal(bz, &file))
	require.NotEmpty(t, file.Vectors)
	for _, v := range file.Vectors {
		got := Claim{
			Address: v.Address, Action: v.Action, Precision: v.Precision,
			Country: v.Country, City: v.City, Timestamp: v.Timestamp, Nonce: v.Nonce,
		}.SigningBytes()
		require.Equal(t, v.Message, string(got), v.Name)
	}
}

func TestClaimValidate(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	ok := Claim{
		Address: "aether1example", Action: ActionSet, Precision: PrecisionCountry,
		Timestamp: now.Unix(), Nonce: "0123456789abcdef0123456789abcdef",
	}
	require.NoError(t, ok.Validate(now))
	require.Error(t, ok.Validate(now.Add(10*time.Minute)))
	ok.Action = "drop"
	require.Error(t, ok.Validate(now))
	ok.Action = ActionSet
	ok.City = "  Chicago"
	require.Error(t, ok.Validate(now), "the signed city is the cleaned city")
	ok.City = "1.2.3.4"
	require.Error(t, ok.Validate(now))
	ok.City = ""
	ok.Nonce = "short"
	require.Error(t, ok.Validate(now))
}

func TestPlace_CountryDropsTheCity(t *testing.T) {
	got, err := Place(Geo{Country: "US", City: "Chicago", Lat: 41.878113, Lon: -87.629798}, PrecisionCountry, "", "")
	require.NoError(t, err)
	require.Equal(t, PrecisionCountry, got.Precision)
	require.Equal(t, "US", got.Country)
	require.Equal(t, "N. America", got.Region)
	require.Empty(t, got.City)
	us, ok := LookupCountry("US")
	require.True(t, ok)
	require.Equal(t, us.Lat, got.Lat)
	require.Equal(t, us.Lon, got.Lon)
	require.NotEqual(t, 41.88, got.Lat, "a country pin is the country's middle, not the lookup's city")
}

func TestPlace_CityRoundsToTwoDecimals(t *testing.T) {
	got, err := Place(Geo{Country: "US", City: "Chicago", Lat: 41.878113, Lon: -87.629798}, PrecisionCity, "", "")
	require.NoError(t, err)
	require.Equal(t, PrecisionCity, got.Precision)
	require.Equal(t, "Chicago", got.City)
	require.Equal(t, 41.88, got.Lat)
	require.Equal(t, -87.63, got.Lon)
}

func TestPlace_OverrideCountryIsOnlyThatCountry(t *testing.T) {
	got, err := Place(Geo{Country: "US", City: "Chicago", Lat: 41.878113, Lon: -87.629798}, PrecisionCity, "JP", "Chicago")
	require.NoError(t, err)
	require.Equal(t, PrecisionCountry, got.Precision)
	require.Equal(t, "JP", got.Country)
	require.Empty(t, got.City)
	jp, ok := LookupCountry("JP")
	require.True(t, ok)
	require.Equal(t, jp.Lat, got.Lat)
	require.Equal(t, jp.Lon, got.Lon)

	_, err = Place(Geo{Country: "US", City: "Chicago", Lat: 41.8, Lon: -87.6}, PrecisionCountry, "ZZ", "")
	require.Error(t, err)
}

func TestPlace_CityOverrideKeepsTheRoundedPoint(t *testing.T) {
	got, err := Place(Geo{Country: "US", City: "Chicago", Lat: 41.878113, Lon: -87.629798}, PrecisionCity, "", "Springfield")
	require.NoError(t, err)
	require.Equal(t, "Springfield", got.City)
	require.Equal(t, 41.88, got.Lat)
	require.Equal(t, -87.63, got.Lon)

	_, err = Place(Geo{Country: "US", Lat: 41.8, Lon: -87.6}, PrecisionCity, "", "1.2.3.4")
	require.Error(t, err)
}

func TestCleanCity(t *testing.T) {
	got, err := CleanCity("  São Paulo  ")
	require.NoError(t, err)
	require.Equal(t, "São Paulo", got)
	_, err = CleanCity("host 203.0.113.7")
	require.Error(t, err)
}

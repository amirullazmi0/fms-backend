package scheduler

import (
	"testing"

	"github.com/amirullazmi0/fms-backend/internal/dto"
)

func TestAutoActivity(t *testing.T) {
	// Pit di selatan, dumping (jetty) ±5,5 km di utaranya.
	pit := dto.MdtSite{ID: "pit", Lat: -6.25, Lng: 106.80, Radius: 150,
		Zones: []dto.SiteZone{{Kind: "queue", Lat: -6.2525, Lng: 106.80, Radius: 60}}}
	jetty := dto.MdtSite{ID: "jetty", Lat: -6.20, Lng: 106.80, Radius: 200}
	at := func(lat float64, angle int) dto.DevicePos { return dto.DevicePos{Lat: lat, Lng: 106.80, Angle: angle} }

	cases := []struct {
		name  string
		pos   dto.DevicePos
		speed int
		want  string
	}{
		{"diam di pit = loading", at(-6.25, 0), 0, "LOAD"},
		{"zona antre pit", at(-6.2525, 0), 0, "Q_LOAD"},
		{"manuver di pit", at(-6.2495, 0), 12, ""},
		{"diam di jetty = dumping", at(-6.20, 0), 0, "DUMP"},
		{"diam dekat jetty tanpa zona antre = antre", at(-6.2035, 0), 0, "Q_DUMP"},
		{"jalan ke utara = hauling", at(-6.23, 0), 30, "HAUL"},
		{"jalan ke selatan = return", at(-6.23, 180), 35, "RETURN"},
		{"berhenti di jalan = tidak jelas", at(-6.23, 0), 0, ""},
	}
	for _, c := range cases {
		if got := autoActivity(c.pos, c.speed, pit, jetty); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

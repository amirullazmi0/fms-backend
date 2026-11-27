package tracker

import (
	"testing"
	"time"

	"github.com/amirullazmi0/fms-backend/internal/dto"
)

func TestKeepJSONRecord(t *testing.T) {
	base := dto.AvlRecord{AvlHead: dto.AvlHead{Time: 1_000_000, Lat: -6.19, Lng: 106.76, Valid: true}, Io: dto.IoMap{"239": 1.0, "2": 0.0}}
	at := func(sec int64, mod func(*dto.AvlRecord)) dto.AvlRecord {
		r := base
		r.Time = base.Time + sec*1000
		r.Io = dto.IoMap{"239": 1.0, "2": 0.0}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	min := time.Minute
	cases := []struct {
		name string
		last *dto.AvlRecord
		rec  dto.AvlRecord
		iv   time.Duration
		want bool
	}{
		{"record pertama", nil, at(0, nil), min, true},
		{"interval 0 simpan semua", &base, at(5, nil), 0, true},
		{"diam 5 detik dilewati", &base, at(5, nil), min, false},
		{"diam 60 detik disimpan", &base, at(60, nil), min, true},
		{"jalan disimpan", &base, at(5, func(r *dto.AvlRecord) { r.Speed = 20 }), min, true},
		{"kunci kontak berubah", &base, at(5, func(r *dto.AvlRecord) { r.Io["239"] = 0.0 }), min, true},
		{"bak naik", &base, at(5, func(r *dto.AvlRecord) { r.Io["2"] = 1.0 }), min, true},
		{"tegangan berubah tetap dilewati", &base, at(5, func(r *dto.AvlRecord) { r.Io["66"] = 27400.0 }), min, false},
		{"pindah 100 m", &base, at(5, func(r *dto.AvlRecord) { r.Lat = -6.1909 }), min, true},
		{"data tertunda lebih lama", &base, at(-30, nil), min, true},
	}
	for _, c := range cases {
		if got := keepJSONRecord(c.last, c.rec, c.iv); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

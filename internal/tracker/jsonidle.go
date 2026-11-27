package tracker

// Penghemat data untuk alat JSON: saat unit diam (nganggur), record disimpan paling sering
// sekali per interval (JSON_IDLE_SAVE_SECONDS, default 60 detik). Record tetap disimpan kalau:
//   - unit jalan (kecepatan >= idleSpeedKmh),
//   - status penting berubah (kunci kontak, DIN1-4, bak, iButton, output),
//   - unit pindah lebih dari idleMoveM meter dari record terakhir yang disimpan,
//   - record lebih lama dari record terakhir (data tertunda yang dikirim belakangan).

import (
	"fmt"
	"math"
	"time"

	"github.com/amirullazmi0/fms-backend/internal/dto"
)

const (
	idleSpeedKmh = 3
	idleMoveM    = 30
)

// idleWatchIo: IO yang perubahannya selalu disimpan. IO analog (tegangan, BBM, RPM) sengaja
// tidak dibandingkan karena nilainya bergeser terus.
var idleWatchIo = []string{"1", "2", "3", "4", "239", "240", "78", "179", "180"}

// keepJSONRecord memutuskan apakah rec disimpan, dibandingkan record terakhir yang disimpan.
func keepJSONRecord(last *dto.AvlRecord, rec dto.AvlRecord, interval time.Duration) bool {
	if interval <= 0 || last == nil {
		return true
	}
	if rec.Time < last.Time {
		return true
	}
	if rec.Speed >= idleSpeedKmh {
		return true
	}
	if time.Duration(rec.Time-last.Time)*time.Millisecond >= interval {
		return true
	}
	for _, id := range idleWatchIo {
		if fmt.Sprint(rec.Io[id]) != fmt.Sprint(last.Io[id]) {
			return true
		}
	}
	if rec.Valid && last.Valid && distanceM(last.Lat, last.Lng, rec.Lat, rec.Lng) > idleMoveM {
		return true
	}
	return false
}

// thinJSON membuang record diam yang terlalu rapat. Caller tidak memegang t.mu.
func (t *Tracker) thinJSON(id string, recs []dto.AvlRecord) (keep []dto.AvlRecord, skipped int) {
	interval := t.cfg.Device.JSONIdleSave
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, rec := range recs {
		var last *dto.AvlRecord
		if l, ok := t.jsonLastSaved[id]; ok {
			last = &l
		}
		if !keepJSONRecord(last, rec, interval) {
			skipped++
			continue
		}
		keep = append(keep, rec)
		if last == nil || rec.Time >= last.Time {
			t.jsonLastSaved[id] = rec
		}
	}
	return keep, skipped
}

func distanceM(aLat, aLng, bLat, bLng float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	x := math.Pow(math.Sin(rad(bLat-aLat)/2), 2) + math.Cos(rad(aLat))*math.Cos(rad(bLat))*math.Pow(math.Sin(rad(bLng-aLng)/2), 2)
	return 6371000 * 2 * math.Atan2(math.Sqrt(x), math.Sqrt(1-x))
}

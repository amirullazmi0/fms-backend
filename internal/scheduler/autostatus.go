package scheduler

// A2: status otomatis dari GPS. Untuk tiap DT bertugas di shift aktif, aktivitas dibaca dari posisi
// terhadap pit (loading) dan dumping rute + kecepatan + arah:
//
//	zona spot / diam di radius pit      -> LOAD      zona spot / diam di radius dumping -> DUMP
//	zona antre / diam dekat pit          -> Q_LOAD    zona antre / diam dekat dumping    -> Q_DUMP
//	jalan menuju dumping                 -> HAUL      jalan menuju pit                   -> RETURN
//
// Status ditulis dengan source "auto". Status otomatis hanya mengganti status yang kosong atau yang
// juga salah satu kode di atas: delay pilihan operator / supervisor / jadwal istirahat (P2H, Ishoma,
// BD, Refueling, ...) tidak pernah ditimpa. Aktivitas baru harus bertahan holdSec dulu (anti kedip).

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/amirullazmi0/fms-backend/internal/dto"
	"github.com/amirullazmi0/fms-backend/internal/repository"
)

const (
	FeatureAutoStatus = "auto_status"
	autoStatusEvery   = 20_000
	autoFreshMs       = 3 * 60_000
	autoStillKmh      = 3
	autoApproachM     = 300
)

// autoCodes: kode yang diisi status otomatis (dan boleh digantinya).
var autoCodes = map[string]bool{"HAUL": true, "LOAD": true, "DUMP": true, "RETURN": true, "Q_LOAD": true, "Q_DUMP": true}

type autoPending struct {
	code  string
	since int64
}

// WithFeatures: status otomatis dikendalikan dari menu Fitur.
func (s *Scheduler) WithFeatures(f repository.FeatureRepository) *Scheduler {
	s.features = f
	s.autoPend = map[string]autoPending{}
	return s
}

func (s *Scheduler) autoStatusHold(ctx context.Context) (int64, bool) {
	if s.features == nil {
		return 0, false
	}
	f, err := s.features.Get(ctx, FeatureAutoStatus)
	if err != nil || f == nil || !f.Enabled {
		return 0, false
	}
	cfg := struct {
		HoldSec int `json:"holdSec"`
	}{HoldSec: 60}
	if len(f.Config) > 0 {
		_ = json.Unmarshal(f.Config, &cfg)
	}
	return int64(max(0, cfg.HoldSec)) * 1000, true
}

func (s *Scheduler) checkAutoStatus(ctx context.Context, now int64) {
	if s.mdt == nil || now-s.lastAuto < autoStatusEvery {
		return
	}
	s.lastAuto = now
	hold, on := s.autoStatusHold(ctx)
	if !on {
		clear(s.autoPend)
		return
	}
	units, err := s.mdt.ActiveDutyUnits(ctx)
	if err != nil || len(units) == 0 {
		return
	}
	codes, err := s.mdt.DelayCodes(ctx, true)
	if err != nil {
		return
	}
	byCode := map[string]dto.DelayCode{}
	for _, c := range codes {
		byCode[c.Code] = c
	}
	cur, err := s.mdt.CurrentStatuses(ctx)
	if err != nil {
		return
	}
	var inserts []dto.UnitStatusInput
	for _, imei := range units {
		pos, speed, ok := s.tracker.Snapshot(imei)
		if !ok || now-pos.Time > autoFreshMs {
			delete(s.autoPend, imei)
			continue
		}
		duty, err := s.mdt.Duty(ctx, imei)
		if err != nil || duty == nil || duty.ShiftStatus != "active" {
			continue
		}
		code := autoActivity(pos, speed, duty.Loading, duty.Unloading)
		c, known := byCode[code]
		if code == "" || !known {
			delete(s.autoPend, imei)
			continue
		}
		if l, has := cur[imei]; has && l.DelayCode != nil {
			if *l.DelayCode == code || !autoCodes[*l.DelayCode] {
				delete(s.autoPend, imei)
				continue
			}
		}
		p, seen := s.autoPend[imei]
		if !seen || p.code != code {
			s.autoPend[imei] = autoPending{code: code, since: pos.Time}
			if hold > 0 {
				continue
			}
			p = s.autoPend[imei]
		}
		if now-p.since < hold {
			continue
		}
		delete(s.autoPend, imei)
		start := p.since
		if l, has := cur[imei]; has && start <= l.StartAt {
			start = l.StartAt + 1 // tidak boleh mendahului status yang sedang berlaku
		}
		driver := duty.DriverID
		inserts = append(inserts, dto.UnitStatusInput{Imei: imei, DriverID: &driver, DelayCode: code, Status: c.Status, StartAt: start, Source: "auto"})
	}
	if len(inserts) == 0 {
		return
	}
	if _, err := s.mdt.InsertStatuses(ctx, inserts); err != nil {
		s.log("Status otomatis gagal disimpan: " + err.Error())
		return
	}
	for _, in := range inserts {
		s.tracker.Broadcast(map[string]any{"type": "unit_status", "imei": in.Imei})
	}
	s.tracker.Changed("unit_status")
	s.log(fmt.Sprintf("Status otomatis: %d unit diperbarui", len(inserts)))
}

// autoActivity: kode status dari posisi, atau "" bila tidak jelas (manuver di site, berhenti di jalan).
func autoActivity(pos dto.DevicePos, speed int, load, dump dto.MdtSite) string {
	if c := autoAtSite(pos, speed, load, "LOAD", "Q_LOAD"); c != "" {
		return c
	}
	if c := autoAtSite(pos, speed, dump, "DUMP", "Q_DUMP"); c != "" {
		return c
	}
	if autoInSite(pos, load) || autoInSite(pos, dump) || speed < autoStillKmh {
		return ""
	}
	heading := float64(pos.Angle)
	toDump := angleDiff(heading, bearingTo(pos.Lat, pos.Lng, dump.Lat, dump.Lng))
	toLoad := angleDiff(heading, bearingTo(pos.Lat, pos.Lng, load.Lat, load.Lng))
	if toDump <= toLoad {
		return "HAUL"
	}
	return "RETURN"
}

func autoInSite(pos dto.DevicePos, s dto.MdtSite) bool {
	return s.ID != "" && distM(pos.Lat, pos.Lng, s.Lat, s.Lng) <= float64(s.Radius)
}

func autoAtSite(pos dto.DevicePos, speed int, s dto.MdtSite, work, queue string) string {
	if s.ID == "" {
		return ""
	}
	hasQueue, hasSpot := false, false
	for _, z := range s.Zones {
		in := distM(pos.Lat, pos.Lng, z.Lat, z.Lng) <= float64(z.Radius)
		switch z.Kind {
		case "spot":
			hasSpot = true
			if in {
				return work
			}
		case "queue":
			hasQueue = true
			if in {
				return queue
			}
		}
	}
	d := distM(pos.Lat, pos.Lng, s.Lat, s.Lng)
	if d <= float64(s.Radius) {
		if hasSpot || speed >= autoStillKmh {
			return "" // manuver di site
		}
		return work
	}
	if !hasQueue && speed < autoStillKmh && d <= float64(s.Radius)+autoApproachM {
		return queue
	}
	return ""
}

func distM(aLat, aLng, bLat, bLng float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	x := math.Pow(math.Sin(rad(bLat-aLat)/2), 2) + math.Cos(rad(aLat))*math.Cos(rad(bLat))*math.Pow(math.Sin(rad(bLng-aLng)/2), 2)
	return 6371000 * 2 * math.Atan2(math.Sqrt(x), math.Sqrt(1-x))
}

func bearingTo(aLat, aLng, bLat, bLng float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	y := math.Sin(rad(bLng-aLng)) * math.Cos(rad(bLat))
	x := math.Cos(rad(aLat))*math.Sin(rad(bLat)) - math.Sin(rad(aLat))*math.Cos(rad(bLat))*math.Cos(rad(bLng-aLng))
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

func angleDiff(a, b float64) float64 {
	return math.Abs(math.Mod(a-b+540, 360) - 180)
}

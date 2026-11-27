package tracker

// Jalur JSON: tracker pihak ketiga yang tidak bicara Teltonika mengirim objek JSON lewat
// TCP di port yang sama (DEVICE_PORT). Koneksi dideteksi dari byte pertama: '{' atau '['
// = JSON, selain itu = handshake IMEI Teltonika.
//
// Format yang diterima (satu atau beberapa objek per koneksi, boleh dipisah newline):
//
//	{"data":{"epoch":1794556916,"device_id":50010,"latitude":-6.19,"longitude":106.76,
//	         "altitude":62.1,"speed":0.06,"io1":0,"io2":1,"io3":1,"io4":1,
//	         "flag":"1","rs232":"","rs485":""}}
//
// "data" boleh berupa array, dan objek tanpa pembungkus "data" juga diterima.
// Server membalas satu baris JSON per objek: {"status":"ok","saved":n} atau {"status":"error",...}.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"

	"strconv"
	"strings"
	"time"

	"github.com/amirullazmi0/fms-backend/internal/dto"
	"github.com/amirullazmi0/fms-backend/pkg/logger"
	"github.com/amirullazmi0/fms-backend/pkg/validator"
	"go.uber.org/zap"
)

var jsonIDPattern = validator.DeviceIDPattern

// jsonOfflineAfter: alat JSON biasanya buka-tutup koneksi tiap kirim, jadi status online
// tidak mengikuti socket. Alat dianggap offline kalau tidak ada data selama ini.
const jsonOfflineAfter = 3 * time.Minute

// JSONTrackerModel: tracker_model yang diisi otomatis untuk alat yang masuk lewat jalur JSON.
const JSONTrackerModel = "JSON"

type jsonRecord struct {
	Epoch     json.Number    `json:"epoch"`
	DeviceID  any            `json:"device_id"`
	Imei      any            `json:"imei"`
	Latitude  flexNum        `json:"latitude"`
	Longitude flexNum        `json:"longitude"`
	Altitude  flexNum        `json:"altitude"`
	Speed     flexNum        `json:"speed"`
	Angle     flexNum        `json:"angle"`
	Sats      flexNum        `json:"satellites"`
	Io1       flexNum        `json:"io1"`
	Io2       flexNum        `json:"io2"`
	Io3       flexNum        `json:"io3"`
	Io4       flexNum        `json:"io4"`
	Ignition  any            `json:"ignition"`
	Io        map[string]any `json:"io"`
	Flag      any            `json:"flag"`
	Rs232     string         `json:"rs232"`
	Rs485     string         `json:"rs485"`
}

// flexNum menerima angka biasa (62.1) maupun angka dalam teks ("62.1"). null atau "" = tidak diisi.
type flexNum struct {
	V   float64
	Set bool
}

func (f *flexNum) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
		if s == "" {
			return nil
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("angka tidak valid %s", string(b))
	}
	f.V, f.Set = v, true
	return nil
}

func isJSONStart(b byte) bool { return b == '{' || b == '[' }

// emptyToNil: "" atau spasi dianggap tidak diisi.
func emptyToNil(v any) any {
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return nil
	}
	return v
}

// jsonIMEI menerima IMEI 15 digit sebagai angka atau teks.
func jsonIMEI(v any) (string, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = strings.TrimSpace(x)
	case json.Number:
		s = x.String()
	default:
		return "", false
	}
	return s, imeiPattern.MatchString(s)
}

// unitID: ID unit di FMS. imei (15 digit) dipakai kalau diisi, supaya data JSON menyatu dengan
// tracker Teltonika di unit yang sama; kalau kosong pakai device_id.
func (r jsonRecord) unitID() (string, error) {
	if im := emptyToNil(r.Imei); im != nil {
		id, ok := jsonIMEI(im)
		if !ok {
			return "", fmt.Errorf("imei tidak valid %v (harus 15 digit)", im)
		}
		return id, nil
	}
	id, ok := jsonDeviceID(r.DeviceID)
	if !ok {
		return "", fmt.Errorf("device_id tidak valid %v", r.DeviceID)
	}
	return id, nil
}

func jsonDeviceID(v any) (string, bool) {
	var id string
	switch x := v.(type) {
	case string:
		id = strings.TrimSpace(x)
	case json.Number:
		id = x.String()
	case float64:
		id = strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return "", false
	}
	return id, jsonIDPattern.MatchString(id)
}

// toAvl maps a JSON record onto the AVL shape the rest of the backend uses.
func (r jsonRecord) toAvl(now int64) (dto.AvlRecord, error) {
	ts := now
	if s := r.Epoch.String(); s != "" {
		f, err := r.Epoch.Float64()
		if err != nil {
			return dto.AvlRecord{}, fmt.Errorf("epoch tidak valid %q", s)
		}
		ts = int64(f)
		if ts < 1e12 { // detik -> milidetik
			ts *= 1000
		}
	}
	lat, lng := r.Latitude.V, r.Longitude.V
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return dto.AvlRecord{}, fmt.Errorf("koordinat di luar jangkauan (%v, %v)", lat, lng)
	}
	rec := dto.AvlRecord{
		AvlHead: dto.AvlHead{
			Time:  ts,
			Lat:   lat,
			Lng:   lng,
			Alt:   int(math.Round(r.Altitude.V)),
			Speed: int(math.Round(r.Speed.V)),
			Valid: lat != 0 || lng != 0,
		},
		Io: dto.IoMap{},
	}
	if r.Angle.Set {
		rec.Angle = int(math.Round(r.Angle.V))
	}
	if r.Sats.Set {
		rec.Sats = int(r.Sats.V)
	}
	// "io": nilai AVL IO asli FMC. Kunci = AVL ID, nilai mentah sebelum skala (sama seperti Codec 8E).
	for k, v := range r.Io {
		id, err := strconv.Atoi(strings.TrimSpace(k))
		if err != nil || id < 1 || id > 65535 {
			return dto.AvlRecord{}, fmt.Errorf("io: AVL ID tidak valid %q", k)
		}
		val, err := jsonIoValue(id, v)
		if err != nil {
			return dto.AvlRecord{}, fmt.Errorf("io %q: %w", k, err)
		}
		if val != nil {
			rec.Io[strconv.Itoa(id)] = val
		}
	}
	// io1..io4 -> DIN1..DIN4 (AVL ID 1..4). Menimpa "io" kalau dua-duanya diisi.
	for id, v := range map[string]flexNum{"1": r.Io1, "2": r.Io2, "3": r.Io3, "4": r.Io4} {
		if v.Set {
			rec.Io[id] = v.V
		}
	}
	// ignition -> AVL 239 (trip, jam mesin, status mesin nyala). Menimpa io["239"].
	if r.Ignition != nil {
		on, err := jsonBool(r.Ignition)
		if err != nil {
			return dto.AvlRecord{}, fmt.Errorf("ignition: %w", err)
		}
		rec.Io["239"] = 0.0
		if on {
			rec.Io["239"] = 1.0
		}
	}
	return rec, nil
}

// jsonIoValue: angka -> float64, bool -> 0/1, null dilewati. Teks berisi angka ("1450") jadi angka,
// kecuali iButton (AVL 78) yang memang hex dan tetap teks.
func jsonIoValue(id int, v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return nil, fmt.Errorf("angka tidak valid %q", x.String())
		}
		return f, nil
	case bool:
		if x {
			return 1.0, nil
		}
		return 0.0, nil
	case string:
		t := strings.TrimSpace(x)
		if id != 78 {
			if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, nil
			}
		}
		return t, nil
	}
	return nil, errors.New("harus angka atau string")
}

// jsonBool menerima true/false, 0/1, atau "0"/"1"/"on"/"off".
func jsonBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return false, fmt.Errorf("nilai tidak valid %q", x.String())
		}
		return f != 0, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "on":
			return true, nil
		case "0", "false", "off":
			return false, nil
		}
	}
	return false, errors.New("harus true/false atau 0/1")
}

// decodeJSONPayload accepts {"data":{...}}, {"data":[...]}, {...} or [...].
func decodeJSONPayload(raw json.RawMessage) ([]jsonRecord, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return nil, errors.New("payload kosong")
	}
	if raw[0] == '{' {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, err
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			return decodeJSONPayload(env.Data)
		}
		var one jsonRecord
		if err := unmarshalNumber(raw, &one); err != nil {
			return nil, err
		}
		return []jsonRecord{one}, nil
	}
	var many []jsonRecord
	if err := unmarshalNumber(raw, &many); err != nil {
		return nil, err
	}
	return many, nil
}

func unmarshalNumber(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return dec.Decode(v)
}

// handleJSON serves a JSON connection. head holds bytes already read from raw.
func (t *Tracker) handleJSON(ctx context.Context, raw net.Conn, c *deviceConn, head []byte) {
	remote := raw.RemoteAddr().String()
	dec := json.NewDecoder(io.MultiReader(strings.NewReader(string(head)), raw))
	reply := func(v map[string]any) {
		b, _ := json.Marshal(v)
		_ = c.write(append(b, '\n'))
	}
	for {
		_ = raw.SetReadDeadline(time.Now().Add(idleTimeout))
		var msg json.RawMessage
		if err := dec.Decode(&msg); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				var ne net.Error
				if !(errors.As(err, &ne) && ne.Timeout()) {
					t.Log("error", "", fmt.Sprintf("JSON dari %s rusak: %v", remote, err), "warn")
					reply(map[string]any{"status": "error", "error": "JSON rusak: " + err.Error()})
				}
			}
			return
		}
		saved, err := t.ingestJSON(ctx, remote, msg)
		payload := clipLog(compactJSON(msg), jsonLogMax)
		device := peekDeviceID(msg)
		if err != nil {
			t.Log("error", "", fmt.Sprintf("Tolak JSON dari %s: %v", remote, err), "warn")
			logger.Warn(logger.Label("[JSON DITOLAK]", logger.LabelRed), zap.String("device_id", device), zap.String("dari", remote),
				zap.String("alasan", err.Error()), zap.String("payload", payload))
			reply(map[string]any{"status": "error", "error": err.Error()})
			continue
		}
		logger.Info(logger.Label("[JSON MASUK]", logger.LabelGreen), zap.String("device_id", device), zap.String("dari", remote),
			zap.Int("tersimpan", saved), zap.String("payload", payload))
		reply(map[string]any{"status": "ok", "saved": saved})
	}
}

func (t *Tracker) ingestJSON(ctx context.Context, remote string, msg json.RawMessage) (int, error) {
	items, err := decodeJSONPayload(msg)
	if err != nil {
		return 0, err
	}
	now := time.Now().UnixMilli()
	byDevice := map[string][]dto.AvlRecord{}
	var order []string
	for _, it := range items {
		id, err := it.unitID()
		if err != nil {
			return 0, err
		}
		rec, err := it.toAvl(now)
		if err != nil {
			return 0, err
		}
		if _, seen := byDevice[id]; !seen {
			order = append(order, id)
		}
		byDevice[id] = append(byDevice[id], rec)
	}
	if len(order) > 0 {
		t.Log("raw", order[0], "<< JSON "+compactJSON(msg), "info")
	}

	total := 0
	for _, id := range order {
		if err := t.touchJSONDevice(ctx, id, remote); err != nil {
			return total, fmt.Errorf("gagal daftarin alat %s: %w", id, err)
		}
		recs, idle := t.thinJSON(id, byDevice[id])
		if idle > 0 {
			t.Log("data", id, fmt.Sprintf("%d record unit diam dilewati (disimpan tiap %s)", idle, t.cfg.Device.JSONIdleSave), "info")
		}
		if len(recs) == 0 {
			continue
		}
		fresh, err := t.devices.SaveRecords(ctx, id, recs)
		if err != nil {
			return total, fmt.Errorf("gagal simpan ke database: %w", err)
		}
		t.mu.Lock()
		t.counts.Records += len(fresh)
		for _, rec := range fresh {
			t.ingest(id, rec, true)
		}
		onLate := t.onLate
		t.mu.Unlock()
		if onLate != nil && len(fresh) > 0 && fresh[0].Time < time.Now().UnixMilli()-lateAfterMs {
			onLate(id, fresh[0].Time, fresh[len(fresh)-1].Time)
		}
		for _, rec := range fresh {
			t.Log("data", id, fmt.Sprintf("JSON %s lat %.6f lng %.6f %d km/h", isoTime(rec.Time), rec.Lat, rec.Lng, rec.Speed), "info")
		}
		if dup := len(recs) - len(fresh); dup > 0 {
			t.Log("data", id, fmt.Sprintf("%d record kiriman ulang dilewati (sudah ada di database)", dup), "info")
		}
		total += len(fresh)
	}
	return total, nil
}

// touchJSONDevice registers the device, marks it online and (re)arms its offline timer.
func (t *Tracker) touchJSONDevice(ctx context.Context, id, remote string) error {
	isNew, err := t.devices.EnsureDevice(ctx, id)
	if err != nil {
		return err
	}
	if err := t.devices.MarkConnected(ctx, id, remote); err != nil {
		return err
	}
	// Model tracker = "JSON" (jalur masuknya pasti), kecuali sudah diisi manual.
	t.mu.Lock()
	needModel := t.getDevice(id).TrackerModel == nil || *t.getDevice(id).TrackerModel == ""
	t.mu.Unlock()
	if needModel {
		if err := t.devices.SetTrackerModelIfEmpty(ctx, id, JSONTrackerModel); err != nil {
			return err
		}
	}
	now := time.Now().UnixMilli()
	t.mu.Lock()
	d := t.getDevice(id)
	if needModel && (d.TrackerModel == nil || *d.TrackerModel == "") {
		d.TrackerModel = strp(JSONTrackerModel)
	}
	wasOnline := d.Online
	d.Online = true
	d.Remote = strp(remote)
	d.LastSeen = i64p(now)
	if !wasOnline {
		d.ConnectedAt = i64p(now)
	}
	if isNew {
		d.FirstSeen = i64p(now)
		t.counts.Devices++
		t.pushEvent(dto.FleetEvent{Time: now, Imei: id, Level: "info", Kind: "new", Text: "Alat baru terdaftar (JSON)"})
	}
	if !wasOnline {
		t.pushEvent(dto.FleetEvent{Time: now, Imei: id, Level: "info", Kind: "online", Text: fmt.Sprintf("Mulai kirim data JSON (%s)", remote)})
	}
	if tm, ok := t.jsonTimers[id]; ok {
		tm.Stop()
	}
	t.jsonTimers[id] = time.AfterFunc(jsonOfflineAfter, func() { t.jsonOffline(id, now) })
	t.broadcastDevice(d)
	t.mu.Unlock()

	if !wasOnline {
		t.Log("conn", id, fmt.Sprintf("Alat JSON terhubung dari %s", remote), "info")
	}
	if isNew {
		t.Log("conn", id, "Alat baru (JSON), ditambahkan ke database", "info")
	}
	return nil
}

func (t *Tracker) jsonOffline(id string, armedAt int64) {
	t.mu.Lock()
	d, ok := t.state[id]
	if !ok || !d.Online || d.LastSeen == nil || *d.LastSeen != armedAt {
		t.mu.Unlock()
		return
	}
	if _, tcp := t.conns[id]; tcp { // sekarang pakai koneksi Teltonika
		t.mu.Unlock()
		return
	}
	delete(t.jsonTimers, id)
	d.Online = false
	t.pushEvent(dto.FleetEvent{Time: time.Now().UnixMilli(), Imei: id, Level: "info", Kind: "offline", Text: fmt.Sprintf("Tidak ada data JSON selama %d menit", int(jsonOfflineAfter.Minutes()))})
	t.broadcastDevice(d)
	t.mu.Unlock()
	t.Log("conn", id, "Alat JSON dianggap offline (tidak ada data)", "info")
}

// jsonLogMax: panjang payload maksimum yang dicetak di log server per kiriman.
const jsonLogMax = 2000

func clipLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + fmt.Sprintf("... (+%d byte)", len(s)-n)
}

// peekDeviceID mengambil device_id pertama dari payload untuk label log, juga saat payload ditolak.
func peekDeviceID(raw []byte) string {
	var v any
	if err := unmarshalNumber(raw, &v); err != nil {
		return ""
	}
	for i := 0; i < 3; i++ {
		switch x := v.(type) {
		case []any:
			if len(x) == 0 {
				return ""
			}
			v = x[0]
			continue
		case map[string]any:
			if im, ok := x["imei"]; ok && emptyToNil(im) != nil {
				if s, ok := jsonIMEI(im); ok {
					return s
				}
				return fmt.Sprint(im)
			}
			if id, ok := x["device_id"]; ok {
				s, _ := jsonDeviceID(id)
				if s == "" {
					s = fmt.Sprint(id)
				}
				return s
			}
			if d, ok := x["data"]; ok {
				v = d
				continue
			}
		}
		return ""
	}
	return ""
}

func compactJSON(b []byte) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return string(b)
	}
	return buf.String()
}

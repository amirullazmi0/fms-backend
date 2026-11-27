# fms-backend

## Koneksi alat (tracker → backend)

Alat tidak memakai endpoint HTTP. Alat membuka koneksi **TCP** langsung ke backend:

| Item | Nilai |
|---|---|
| Host (staging) | `fms-backend.apps.arulize.com` |
| Port | `3101` (`DEVICE_PORT`), TCP (bukan UDP) |

Satu port melayani **dua format**. Server melihat byte pertama yang masuk:

- `{` atau `[` → **jalur JSON** (tracker non-Teltonika / sistem pihak ketiga)
- selain itu → **jalur Teltonika** (FMC150 dan keluarga FMB/FMC)

Kode: `internal/tracker/conn.go` (Teltonika) dan `internal/tracker/jsonconn.go` (JSON).
Swagger integrasi tracker: `/swagger-fmc` (spec di `internal/handler/docs/fmc-openapi.yaml`, ikut di-update kalau protokol berubah).

### Jalur Teltonika (Codec 8 / 8E / 12)

1. Alat kirim handshake: 2 byte panjang + IMEI 15 digit (ASCII).
2. Server balas `01` (diterima) atau `00` (ditolak, mis. IMEI bukan 15 digit).
3. Alat kirim paket AVL Codec 8 / 8E. Server simpan ke database dulu, baru balas ACK 4 byte (jumlah record).
   Tanpa ACK, alat akan mengirim ulang.
4. Perintah dari dashboard dikirim lewat Codec 12 di koneksi yang sama.

Data yang bukan protokol Teltonika (dan bukan JSON) ditolak dengan log `Tolak <ip>: bukan protokol Teltonika`
dan koneksi diputus (di sisi pengirim muncul sebagai `connection reset` / `WinError 10054`).

### Jalur JSON

Untuk alat atau sistem yang tidak bisa bicara Teltonika. Kirim objek JSON langsung lewat TCP,
satu atau beberapa objek per koneksi (boleh dipisah newline). Boleh buka-tutup koneksi tiap kirim.

```json
{"data":{"epoch":1794556916,"imei":"864275070000001","device_id":50010,"latitude":-6.190866,"longitude":106.764735,
         "altitude":62.1,"speed":0.06,"io1":0,"io2":1,"io3":1,"io4":1,
         "flag":"1","rs232":"","rs485":""}}
```

Bentuk lain yang juga diterima: `"data"` berupa array, objek tanpa pembungkus `data`, atau array di level atas.
Angka boleh dikirim sebagai angka (`62.1`) atau teks (`"62.1"`); teks kosong `""` dianggap tidak diisi.

| Field | Wajib | Dipetakan ke |
|---|---|---|
| `imei` | ya | IMEI tracker di unit (15 digit, angka atau teks). Dipakai sebagai **ID unit** di FMS kalau diisi |
| `device_id` | ya | ID alat pengirim. Angka atau string, `A-Z a-z 0-9 _ -`, maks 32 karakter. Jadi ID unit hanya kalau `imei` kosong |
| `epoch` | tidak | Waktu GPS. Detik atau milidetik (otomatis). Kosong = waktu server |
| `latitude`, `longitude` | ya | Posisi. `0,0` dianggap tidak valid (tidak menggeser posisi di peta) |
| `altitude` | tidak | Ketinggian (m, dibulatkan) |
| `speed` | tidak | Kecepatan (km/h, dibulatkan) |
| `angle` | tidak | Arah (derajat) |
| `satellites` | tidak | Jumlah satelit |
| `ignition` | sangat disarankan | Mesin / ACC nyala: `1`/`0` atau `true`/`false` → AVL 239 |
| `io1`–`io4` | tidak | DIN1–DIN4 (AVL ID 1–4) |
| `io` | tidak | Objek `{ "<AVL ID>": nilai mentah }`: IO asli FMC (CAN, tegangan, iButton, dll) |
| `flag`, `rs232`, `rs485` | tidak | Belum disimpan |

ID unit = `imei` kalau diisi (harus 15 digit, salah = ditolak), selain itu `device_id`. Dengan `imei`, supaya
data jalur JSON dan data tracker langsung menyatu di unit yang sama. `epoch` = waktu data diambil di truk, bukan waktu kirim.

#### Data yang kami harapkan

Tabel lengkap per input (`ignition`, `io1`–`io4`, ID AVL di `io`, skala, contoh nilai, dipakai untuk apa)
ada di `/swagger-fmc` bagian **Data yang kami harapkan** (`internal/handler/docs/fmc-openapi.yaml`).
Ringkasnya:

| Field | Yang diharapkan | Dipakai untuk |
|---|---|---|
| `ignition` | Kunci kontak / ACC | Trip, jam mesin, idle, status mesin. Tanpa ini trip tidak terbentuk |
| `io1` | ACC (sumber `ignition`) | Data mentah saja |
| `io2` | Pintu bak / dump body | Event "Input 2", kartu **Pintu bak** |
| `io3` | PTO / hidrolik | Event "Input 3", kartu **Input 3** |
| `io4` | Cadangan | Disimpan |
| `io` | `66` aki, `67` baterai FMC, `16` odometer, `78` iButton, `84`/`89` BBM, `85` RPM, `82` pedal, `87` mileage, `110` fuel rate, `115` suhu mesin, `160` DTC, `72` suhu bak | Kartu daya/CAN/BBM, laporan operator, alert mesin |

Nilai di `io` = angka mentah Codec 8E (belum dikali skala, mis. `66: 27400` = 27,4 V). Kalau sambungan di
sisi pengirim berbeda dari tabel ini, pemetaan di `jsonRecord.toAvl` yang disesuaikan.
`ignition` menimpa `io["239"]`, `io1`–`io4` menimpa `io["1"]`–`io["4"]`.

Response server, satu baris per objek:

```json
{"status":"ok","saved":1}
{"status":"error","error":"device_id tidak valid ..."}
```

`saved` bisa `0` kalau record yang sama (alat + `epoch` sama) sudah ada di database: kiriman ulang aman.

Perilaku alat JSON:

- Alat baru otomatis terdaftar saat data pertama masuk (event "Alat baru terdaftar (JSON)").
- `trackerModel` alat JSON otomatis diisi `"JSON"` (hanya kalau masih kosong, isian manual tidak ditimpa).
  Dashboard memakainya untuk label cadangan (`JSON 50010`), label "ID" (bukan "IMEI"), dan teks kartu CAN.
  Tracker Teltonika (FMC150 / FMC650 / ...) belum terdeteksi otomatis: model diisi manual di form "Info unit".
- Di API HTTP, `{imei}` = `imei` alat JSON (atau `device_id` kalau `imei` kosong) (mis. `GET /api/devices/50010`). Validasi ID alat di HTTP
  memakai tag `device_id` (`pkg/validator`): IMEI 15 digit atau `A-Z a-z 0-9 _ -` maks 32 karakter.
  Handshake Teltonika tetap wajib IMEI 15 digit.
- **Unit diam disimpan hemat**: saat kecepatan < 3 km/h, record disimpan paling sering sekali per
  `JSON_IDLE_SAVE_SECONDS` (default 60, `0` = simpan semua). Tetap disimpan langsung kalau unit jalan, kunci
  kontak / DIN1-4 / bak / iButton berubah, unit pindah > 30 m, atau datanya data tertunda (`internal/tracker/jsonidle.go`).
- Status online **tidak mengikuti socket**: alat online selama data masuk, offline setelah 3 menit tanpa data
  (`jsonOfflineAfter`).
- Perintah dari dashboard (Codec 12) tidak bisa dikirim ke alat JSON.
- Ignition (AVL 239) hanya terisi dari field `ignition` (atau `io["239"]`). `io1` tidak otomatis dianggap ACC.
  Alat JSON yang tidak mengirim `ignition` tidak punya trip dan jam mesin.

### Tes cepat

```bash
# JSON (bash, butuh netcat)
echo '{"data":{"device_id":"TEST1","latitude":-6.19,"longitude":106.76,"speed":10}}' | nc fms-backend.apps.arulize.com 3101

# Teltonika: pakai simulator
go run ./cmd/simulator
```

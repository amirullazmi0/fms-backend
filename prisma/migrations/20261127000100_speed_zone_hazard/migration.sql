-- Jenis zona baru: bahaya di jalan (lubang, longsoran, jalan rusak). MDT memberi peringatan setiap
-- kali unit mendekat, berapa pun kecepatannya; overspeed tetap dihitung dari limit_kmh.
ALTER TYPE "speed_zone_kind" ADD VALUE IF NOT EXISTS 'hazard';

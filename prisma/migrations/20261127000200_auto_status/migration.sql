-- A2: status otomatis dari GPS. Bila menyala, status working unit (Hauling, Loading, Dumping, Return,
-- Antre Loading, Antre Dumping) diisi otomatis dari geofence pit / dumping + kecepatan (source auto).
-- Status lain yang dipilih operator / supervisor (P2H, Ishoma, BD, Refueling, ...) tidak ditimpa.
-- holdSec: aktivitas baru harus bertahan selama ini sebelum status diganti (anti kedip).
INSERT INTO "features" ("key", "name", "description", "enabled", "config")
SELECT 'auto_status', 'Status otomatis dari GPS', 'Isi status Hauling / Loading / Dumping / Return / Antre otomatis dari posisi unit terhadap pit dan dumping. Status delay pilihan operator (P2H, Ishoma, BD, dll) tidak ditimpa.', true, '{"holdSec": 60}'
WHERE NOT EXISTS (SELECT 1 FROM "features" WHERE "key" = 'auto_status');

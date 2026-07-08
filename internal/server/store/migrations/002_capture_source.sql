-- Which capture path observed each event: 'proxy' (Open Connect relay,
-- e.g. Uneekor) or 'gspro_log' (GSPro log tail, e.g. Bushnell Launch Pro).
-- NULL on rows ingested before sources existed (all proxy).
ALTER TABLE events ADD COLUMN source TEXT;
ALTER TABLE shots ADD COLUMN source TEXT;

-- Migration 0012: Add optional JSON cover configuration to pages.
ALTER TABLE page ADD COLUMN cover TEXT;

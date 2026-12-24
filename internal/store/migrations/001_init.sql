-- Esquema inicial de la base de datos de Parental Guard.

CREATE TABLE IF NOT EXISTS rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE COLLATE NOCASE,
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'disabled')),
    count_mode TEXT NOT NULL DEFAULT 'shared' CHECK (count_mode IN ('shared', 'per_device')),
    min_queries_per_min INTEGER NOT NULL DEFAULT 2 CHECK (min_queries_per_min >= 1),
    max_gap_minutes INTEGER NOT NULL DEFAULT 3 CHECK (max_gap_minutes >= 0),
    daily_limit_minutes INTEGER NOT NULL DEFAULT 0 CHECK (daily_limit_minutes >= 0),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS rule_services (
    rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
    service_id TEXT NOT NULL,
    PRIMARY KEY (rule_id, service_id)
);

CREATE TABLE IF NOT EXISTS rule_devices (
    rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
    device_ip TEXT NOT NULL,
    label TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (rule_id, device_ip)
);

CREATE TABLE IF NOT EXISTS rule_schedules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
    weekday INTEGER NOT NULL CHECK (weekday >= 0 AND weekday <= 6),
    start_minute INTEGER NOT NULL CHECK (start_minute >= 0 AND start_minute < 1440),
    end_minute INTEGER NOT NULL CHECK (end_minute > start_minute AND end_minute <= 1440),
    UNIQUE (rule_id, weekday, start_minute, end_minute)
);

CREATE INDEX IF NOT EXISTS idx_rule_schedules_rule_id ON rule_schedules (rule_id);

-- En modo shared se usa device_ip = "" para evitar duplicados con NULL en la clave primaria.
CREATE TABLE IF NOT EXISTS daily_usage (
    rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
    usage_date TEXT NOT NULL,
    device_ip TEXT NOT NULL DEFAULT '',
    used_minutes INTEGER NOT NULL DEFAULT 0 CHECK (used_minutes >= 0),
    updated_at TEXT NOT NULL,
    PRIMARY KEY (rule_id, usage_date, device_ip)
);

CREATE INDEX IF NOT EXISTS idx_daily_usage_date ON daily_usage (usage_date);

-- En modo shared se usa device_ip = "" para evitar duplicados con NULL en la clave primaria.
CREATE TABLE IF NOT EXISTS daily_adjustments (
    rule_id INTEGER NOT NULL REFERENCES rules(id) ON DELETE CASCADE,
    usage_date TEXT NOT NULL,
    device_ip TEXT NOT NULL DEFAULT '',
    extra_minutes INTEGER NOT NULL DEFAULT 0 CHECK (extra_minutes >= 0),
    blocked_now INTEGER NOT NULL DEFAULT 0 CHECK (blocked_now IN (0, 1)),
    updated_at TEXT NOT NULL,
    PRIMARY KEY (rule_id, usage_date, device_ip)
);

CREATE INDEX IF NOT EXISTS idx_daily_adjustments_date ON daily_adjustments (usage_date);

CREATE TABLE IF NOT EXISTS querylog_cursor (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_timestamp TEXT NOT NULL DEFAULT '',
    last_entry_key TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

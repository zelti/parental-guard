package store

import "time"

// RuleStatus representa el ciclo de vida de una regla parental.
type RuleStatus string

const (
	// RuleStatusDraft indica una regla guardada como borrador durante el asistente.
	RuleStatusDraft RuleStatus = "draft"
	// RuleStatusActive indica una regla activa cuyo consumo y bloqueos se evalúan.
	RuleStatusActive RuleStatus = "active"
	// RuleStatusDisabled indica una regla desactivada manualmente.
	RuleStatusDisabled RuleStatus = "disabled"
)

// Valid informa si el estado pertenece al conjunto permitido.
func (s RuleStatus) Valid() bool {
	switch s {
	case RuleStatusDraft, RuleStatusActive, RuleStatusDisabled:
		return true
	default:
		return false
	}
}

// CountMode define cómo se agrupa el consumo de tiempo entre los equipos de una regla.
type CountMode string

const (
	// CountModeShared usa una única bolsa de tiempo compartida por todos los equipos de la regla.
	CountModeShared CountMode = "shared"
	// CountModePerDevice asigna una bolsa independiente con el mismo límite a cada equipo.
	CountModePerDevice CountMode = "per_device"
)

// Valid informa si el modo de conteo pertenece al conjunto permitido.
func (m CountMode) Valid() bool {
	switch m {
	case CountModeShared, CountModePerDevice:
		return true
	default:
		return false
	}
}

const (
	// DefaultMinQueriesPerMin es el mínimo de dominios distintos de un servicio consultados en un minuto
	// para considerarlo activo (las consultas repetidas a un mismo dominio cuentan una vez).
	DefaultMinQueriesPerMin = 1
	// DefaultMaxGapMinutes es el máximo de minutos de hueco permitidos entre minutos activos. Las TVs
	// reproduciendo solo consultan un dominio cada ~5 minutos (PLAN.md §3).
	DefaultMaxGapMinutes = 5
	// SharedDeviceIP es la clave de equipo usada en daily_usage y daily_adjustments para reglas compartidas.
	SharedDeviceIP = ""
)

// Rule representa una regla parental completa con sus servicios, equipos y horarios.
type Rule struct {
	ID                int64
	Name              string
	Status            RuleStatus
	CountMode         CountMode
	MinQueriesPerMin  int
	MaxGapMinutes     int
	DailyLimitMinutes int
	Services          []string
	Devices           []RuleDevice
	Schedules         []RuleSchedule
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// NewRule construye una regla en estado borrador con los valores por defecto del dominio.
func NewRule(name string) Rule {
	return Rule{
		Name:             name,
		Status:           RuleStatusDraft,
		CountMode:        CountModeShared,
		MinQueriesPerMin: DefaultMinQueriesPerMin,
		MaxGapMinutes:    DefaultMaxGapMinutes,
	}
}

// RuleDevice asocia una IP de equipo a una regla.
type RuleDevice struct {
	RuleID   int64
	DeviceIP string
	Label    string
}

// RuleSchedule define una franja horaria permitida dentro de un día de la semana (0 = domingo .. 6 = sábado).
type RuleSchedule struct {
	ID          int64
	RuleID      int64
	Weekday     time.Weekday
	StartMinute int
	EndMinute   int
}

// DailyUsage registra los minutos consumidos en una fecha YYYY-MM-DD para una regla y bolsa.
// En reglas con CountModeShared, DeviceIP es SharedDeviceIP ("").
type DailyUsage struct {
	RuleID      int64
	UsageDate   string
	DeviceIP    string
	UsedMinutes int
	UpdatedAt   time.Time
}

// DailyAdjustment representa los ajustes transitorios del día para una regla y bolsa.
// En reglas con CountModeShared, DeviceIP es SharedDeviceIP ("").
type DailyAdjustment struct {
	RuleID       int64
	UsageDate    string
	DeviceIP     string
	ExtraMinutes int
	BlockedNow   bool
	UpdatedAt    time.Time
}

// EffectiveLimit calcula el límite diario efectivo en minutos tras aplicar el ajuste del día.
func (a DailyAdjustment) EffectiveLimit(dailyLimit int) int {
	if a.BlockedNow || dailyLimit < 0 {
		return 0
	}
	return dailyLimit + a.ExtraMinutes
}

// QuerylogCursor guarda la posición de la última entrada procesada del querylog de AdGuard.
type QuerylogCursor struct {
	LastTimestamp time.Time
	LastEntryKey  string
	UpdatedAt     time.Time
}

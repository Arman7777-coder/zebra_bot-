package models

import "time"

type User struct {
	ID        string `gorm:"primaryKey;type:varchar(36)"`
	Phone     string `gorm:"uniqueIndex;type:varchar(20)"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Address struct {
	ID        string    `gorm:"primaryKey;type:varchar(36)"`
	UserID    string    `gorm:"type:varchar(36);index;index:idx_user_type,priority:1;index:idx_user_default,priority:1;index:idx_addresses_user_created,priority:1"`
	Type      string    `gorm:"type:varchar(20);index:idx_user_type,priority:2"`
	Label     string    `gorm:"type:varchar(50)"`
	Address   string    `gorm:"type:text"`
	Latitude  float64   `gorm:"type:decimal(10,8)"`
	Longitude float64   `gorm:"type:decimal(11,8)"`
	IsDefault bool      `gorm:"default:false;index:idx_user_default,priority:2"`
	CreatedAt time.Time `gorm:"index:idx_addresses_user_created,priority:2"`
	UpdatedAt time.Time
}

type TaxiOrder struct {
	ID               string `gorm:"primaryKey;type:varchar(36)"`
	UserID           string `gorm:"type:varchar(36);index;index:idx_orders_user_created,priority:1"`
	OrderNumber      string `gorm:"uniqueIndex;type:varchar(50)"`
	FromAddress      string `gorm:"type:text"`
	ToAddress        string `gorm:"type:text"`
	Status           string `gorm:"type:varchar(20);index:idx_status;index:idx_orders_status_created,priority:1"`
	DriverID         string `gorm:"type:varchar(36)"`
	EstimatedArrival *time.Time
	CreatedAt        time.Time `gorm:"index:idx_created_at;index:idx_orders_user_created,priority:2;index:idx_orders_status_created,priority:2"`
	UpdatedAt        time.Time
}

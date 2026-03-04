package migrations

import (
	"taxi-ai-backend/internal/models"

	"gorm.io/gorm"
)

var Migrations = []Migration{
	{
		Version: 1,
		Name:    "create_users_table",
		Up: func(db *gorm.DB) error {
			return autoMigrateIfMissing(db, &models.User{})
		},
	},
	{
		Version: 2,
		Name:    "create_addresses_table",
		Up: func(db *gorm.DB) error {
			return autoMigrateIfMissing(db, &models.Address{})
		},
	},
	{
		Version: 3,
		Name:    "create_taxi_orders_table",
		Up: func(db *gorm.DB) error {
			return autoMigrateIfMissing(db, &models.TaxiOrder{})
		},
	},
}

func autoMigrateIfMissing(db *gorm.DB, model interface{}) error {
	if db.Migrator().HasTable(model) {
		return nil
	}
	return db.AutoMigrate(model)
}

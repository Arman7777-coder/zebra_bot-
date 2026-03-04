package handlers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/ids"
	"taxi-ai-backend/internal/services/llm"
)

func (h *Handler) getOrCreateUser(phone string) (*models.User, error) {
	var user models.User

	if err := h.store.DB.Where("phone = ?", phone).First(&user).Error; err != nil {
		user = models.User{
			ID:    ids.New(),
			Phone: phone,
		}

		if err := h.store.DB.Create(&user).Error; err != nil {
			return nil, err
		}
	}

	return &user, nil
}

func (h *Handler) listAddresses(userID string) ([]models.Address, error) {
	var addresses []models.Address
	if err := h.store.DB.Where("user_id = ?", userID).Order("created_at desc").Find(&addresses).Error; err != nil {
		return nil, err
	}
	return addresses, nil
}

func (h *Handler) saveAddress(userID string, input llm.SaveAddress) error {
	var count int64
	if err := h.store.DB.Model(&models.Address{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		return errors.New("failed to check address limit")
	}
	if int(count) >= h.cfg.MaxAddressesPerUser {
		return fmt.Errorf("max %d addresses allowed", h.cfg.MaxAddressesPerUser)
	}

	address := models.Address{
		ID:        ids.New(),
		UserID:    userID,
		Type:      input.Type,
		Label:     input.Label,
		Address:   input.Address,
		Latitude:  input.Latitude,
		Longitude: input.Longitude,
		IsDefault: input.IsDefault,
	}

	if address.Label == "" {
		address.Label = input.Type
	}

	if input.IsDefault {
		h.store.DB.Model(&models.Address{}).Where("user_id = ?", userID).Update("is_default", false)
	}

	if err := h.store.DB.Create(&address).Error; err != nil {
		return errors.New("failed to save address")
	}

	h.redis.Del(context.Background(), fmt.Sprintf("user:%s:addresses", userID))
	return nil
}

func (h *Handler) setDefaultAddress(userID, addressType string) error {
	if err := h.store.DB.Model(&models.Address{}).
		Where("user_id = ?", userID).
		Update("is_default", false).Error; err != nil {
		return errors.New("failed to reset default address")
	}
	if err := h.store.DB.Model(&models.Address{}).
		Where("user_id = ? AND type = ?", userID, addressType).
		Update("is_default", true).Error; err != nil {
		return errors.New("failed to update default address")
	}
	return nil
}

func (h *Handler) resolveAddresses(addresses []models.Address, decision llm.Decision, lang string) (string, string, []string, error) {
	from := strings.TrimSpace(decision.FromAddress)
	to := strings.TrimSpace(decision.ToAddress)

	if from == "" && decision.AddressTypeFrom != "" {
		from = findAddressByType(addresses, decision.AddressTypeFrom)
	}
	if to == "" && decision.AddressTypeTo != "" {
		to = findAddressByType(addresses, decision.AddressTypeTo)
	}

	if from == "" {
		msg := missingAddressMessage(lang, decision.AddressTypeFrom, "from")
		return "", "", missingFieldsForDecision(decision, from, to), errors.New(msg)
	}
	if to == "" {
		msg := missingAddressMessage(lang, decision.AddressTypeTo, "to")
		return "", "", missingFieldsForDecision(decision, from, to), errors.New(msg)
	}

	if addressesEqual(from, to) {
		return "", "", []string{"to_address"}, errors.New(sameAddressMessage(lang))
	}

	return from, to, nil, nil
}

func findAddressByType(addresses []models.Address, addressType string) string {
	if strings.HasPrefix(addressType, "label:") {
		label := strings.TrimPrefix(addressType, "label:")
		label = normalizeText(label)
		for _, address := range addresses {
			if normalizeText(address.Label) == label {
				return address.Address
			}
		}
		return ""
	}
	for _, address := range addresses {
		if strings.EqualFold(address.Type, addressType) {
			return address.Address
		}
	}
	return ""
}

func hasAddressType(addresses []models.Address, addressType string) bool {
	for _, address := range addresses {
		if strings.EqualFold(address.Type, addressType) {
			return true
		}
	}
	return false
}

func hasAddressTypeOrLabel(addresses []models.Address, addressType string) bool {
	if strings.TrimSpace(addressType) == "" {
		return false
	}
	return strings.TrimSpace(findAddressByType(addresses, addressType)) != ""
}

func hasAddressLabel(addresses []models.Address, label string) bool {
	if label == "" {
		return false
	}
	label = normalizeText(label)
	for _, address := range addresses {
		if normalizeText(address.Label) == label {
			return true
		}
	}
	return false
}

var customNamesPath = "./data/armenian_names.txt"
var customNamesOnce sync.Once
var customNameTokens = map[string]struct{}{}
var yerevanLocationsPath = "./data/yerevan_locations.tsv"
var yerevanLocationsOnce sync.Once
var yerevanLocationTokens = map[string][]string{}
var nonNameTokens = map[string]struct{}{
	"տաքսի": {}, "կանչիր": {}, "կանչել": {}, "կանչեք": {}, "կանչի": {}, "կանչ": {}, "կանչելու": {},
	"գնանք": {}, "գնալ": {}, "գնա": {}, "գնալու": {}, "գնացող": {}, "գնացեք": {}, "երթանք": {}, "երթալ": {}, "երթա": {}, "երթալու": {}, "երթեք": {},
	"դեպի": {}, "ուր": {}, "ուր ենք գնում": {}, "որտեղ": {}, "որտեղից": {}, "ելակետ": {},
	"մոտակա": {}, "մի": {}, "հատ": {}, "էլ": {}, "հիմա": {}, "արի": {}, "ախր": {}, "հապլա": {}, "ապլա": {},
	"gnaq": {}, "gnanq": {}, "gnank": {}, "gnal": {}, "gnac": {}, "gnalu": {}, "ertank": {}, "ertal": {}, "depi": {},
	"home": {}, "house": {}, "to": {}, "from": {},
}

var kinshipLabels = map[string]string{
	"մամա": "մամա", "մայրիկ": "մայրիկ", "մայր": "մայր", "մայրս": "մայր", "mama": "մամա", "mayrik": "մայրիկ", "mayr": "մայր",
	"պապա": "պապա", "հայրիկ": "հայրիկ", "հայր": "հայր", "պապիկ": "պապիկ", "papa": "պապա", "hayrik": "հայրիկ", "hayr": "հայր", "papik": "պապիկ",
	"քեռի": "քեռի", "քեռ": "քեռի", "քեռու": "քեռի", "qeri": "քեռի", "kerri": "քեռի",
	"հորքուր": "հորքուր", "հորքուրի": "հորքուր", "հորքուրենց": "հորքուր", "horqur": "հորքուր", "horqurenc": "հորքուր",
	"հորաքույր": "հորաքույր", "հորաքույրս": "հորաքույր", "մորաքույր": "մորաքույր", "մորաքույրս": "մորաքույր",
	"քույր": "քույր", "քույրս": "քույր", "kuyr": "քույր",
	"եղբայր": "եղբայր", "եղբորս": "եղբայր", "yeghbayr": "եղբայր",
	"տատիկ": "տատիկ", "տատի": "տատիկ", "tat": "տատիկ", "tatig": "տատիկ",
	"պապ": "պապ", "pap": "պապ",
}

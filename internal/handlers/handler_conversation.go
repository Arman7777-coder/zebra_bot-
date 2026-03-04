package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/llm"

	"github.com/gin-gonic/gin"
)

func (h *Handler) handleTranscript(c *gin.Context, ctx context.Context, user *models.User, transcript, requestID string, location RequestLocation) {
	location = h.resolveUserLocation(user.ID, location)
	addresses, err := h.listAddresses(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load addresses"})
		return
	}

	pending, _ := h.getConversationState(user.ID)
	if pending != nil && pending.CustomLabel != "" && isNonNameLabel(pending.CustomLabel) {
		h.clearConversationState(user.ID)
		pending = nil
	}
	pendingInvalid := false
	if pending != nil && !isValidPendingState(pending) {
		h.clearConversationState(user.ID)
		pending = nil
		pendingInvalid = true
	}
	history := h.getHistory(user.ID)
	currentAddr, currentLat, currentLng, hasLocation := h.resolveCurrentLocation(ctx, location)
	language := detectResponseLanguage(transcript, pending)
	if hasLocation && !h.isLocationAllowed(currentAddr, currentLat, currentLng) {
		message := outsideLocationMessage(language)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "reply_user",
			"message":    message,
		})
		return
	}
	if isCancelIntent(transcript) {
		h.clearConversationState(user.ID)
		message := cancelMessage(language)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "reply_user",
			"message":    message,
		})
		return
	}
	if pendingInvalid && isLikelySelectionInput(transcript) {
		message := resetConversationMessage(language)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    message,
		})
		return
	}
	if isWhereAmIQuestion(transcript) {
		message := whereAmIMessage(language, hasLocation, currentAddr, currentLat, currentLng)
		message = strings.TrimSpace(message + " " + offerTaxiQuestion(language))
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "reply_user",
			"message":    message,
		})
		return
	}
	if isGreetingOnly(transcript) {
		message := greetingMessage(language)
		action := "reply_user"
		if pending != nil && strings.TrimSpace(pending.Question) != "" {
			message = strings.TrimSpace(message + " " + pending.Question)
			action = "ask_clarification"
			h.setConversationState(user.ID, pending)
		} else {
			offer := offerTaxiQuestion(language)
			message = strings.TrimSpace(message + " " + offer)
			action = "ask_clarification"
			h.setConversationState(user.ID, &llm.PendingState{
				Action:   "offer_taxi",
				Question: offer,
			})
		}
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     action,
			"message":    message,
		})
		return
	}
	if isWellbeingQuestion(transcript) && !isTaxiIntent(transcript) && detectPlaceIntent(transcript) == "" && !strings.ContainsAny(transcript, "0123456789") {
		message := wellbeingMessage(language)
		if pending != nil {
			h.setConversationState(user.ID, pending)
		} else {
			h.setConversationState(user.ID, &llm.PendingState{
				Action:   "await_intent",
				Question: message,
			})
		}
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: message},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    message,
		})
		return
	}
	if h.cfg.LLMOnly {
		if h.llm != nil {
			if parsed, err := h.llm.InterpretIntent(ctx, llm.IntentInput{
				Transcript: transcript,
				Addresses:  mapAddressContext(addresses),
			}); err == nil {
				if strings.TrimSpace(parsed.NormalizedText) != "" {
					transcript = parsed.NormalizedText
				}
			}
		}
		h.handleLLMOnly(c, ctx, user, transcript, requestID, location, addresses, history, currentAddr, currentLat, currentLng, hasLocation, language)
		return
	}
	if h.llm != nil && language == "hy" {
		if normalized, err := h.llm.NormalizeArmenian(ctx, transcript); err == nil {
			normalized = strings.TrimSpace(normalized)
			if normalized != "" {
				transcript = normalized
			}
		}
	}
	intent := llm.IntentInterpretation{}
	if h.llm != nil {
		if parsed, err := h.llm.InterpretIntent(ctx, llm.IntentInput{
			Transcript: transcript,
			Addresses:  mapAddressContext(addresses),
		}); err == nil {
			intent = parsed
			if strings.TrimSpace(intent.NormalizedText) != "" {
				transcript = intent.NormalizedText
			}
		}
	}
	intent.PlaceType = strings.ReplaceAll(strings.TrimSpace(intent.PlaceType), "_", " ")
	taxiIntent := isTaxiIntent(transcript) || intent.TaxiIntent
	homeIntent := detectHomeIntent(transcript)
	if intent.HomeRole == "to" || intent.HomeRole == "from" {
		homeIntent = intent.HomeRole
	}
	placeTypeHint := strings.TrimSpace(intent.PlaceType)
	customLabelHint := strings.TrimSpace(intent.CustomLabel)
	if customLabelHint != "" {
		if isNonNameLabel(customLabelHint) || !isLikelyCustomLabel(customLabelHint, addresses) {
			customLabelHint = ""
		}
	}
	if strings.TrimSpace(transcript) != "" {
		debugParts := []string{"normalized=" + transcript}
		if intent.TaxiIntent {
			debugParts = append(debugParts, "intent=taxi")
		}
		if homeIntent != "" {
			debugParts = append(debugParts, "home_role="+homeIntent)
		}
		if placeTypeHint != "" {
			debugParts = append(debugParts, "place_type="+placeTypeHint)
		}
		h.setDebug(user.ID, strings.Join(debugParts, " "))
	}
	if isProfanity(transcript) {
		if pending != nil {
			h.setConversationState(user.ID, pending)
		}
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    profanityMessage(language),
		})
		return
	}
	if pending == nil {
		if addrType := detectAddressChangeIntent(transcript); addrType != "" {
			state := &llm.PendingState{
				Action:        "update_address",
				Step:          "update_address_type",
				AddressTypeTo: addrType,
				Question:      updateAddressQuestion(language, addrType),
			}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
	}
	if pending == nil {
		if h.handleExplicitFromTo(c, ctx, user, transcript, requestID, addresses, currentAddr, currentLat, currentLng, hasLocation, language) {
			return
		}
	}
	if pending == nil && isUnclearInput(transcript) && !taxiIntent && placeTypeHint == "" && detectPlaceIntent(transcript) == "" && !strings.ContainsAny(transcript, "0123456789") {
		h.setConversationState(user.ID, &llm.PendingState{
			Action:   "offer_taxi",
			Question: offerTaxiQuestion(language),
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    unclearInputMessage(language),
		})
		return
	}
	if placeTypeHint == "" {
		placeTypeHint = detectPlaceIntent(transcript)
	}
	if placeTypeHint != "" && pending == nil {
		h.clearConversationState(user.ID)
		if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, placeTypeHint, pending, currentLat, currentLng, hasLocation, language); handled {
			return
		}
	}

	if taxiIntent && placeTypeHint == "" && !isQuestionLike(transcript) && !strings.Contains(transcript, "տուն") {
		if address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true); err == nil || errors.Is(err, errAmbiguousLocation) {
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   candidates,
					Question:     buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			pending := &llm.PendingState{
				Action:    "call_taxi",
				ToAddress: address,
				ToLat:     lat,
				ToLng:     lng,
			}
			h.applyCurrentLocationIfNeeded(pending, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
			pending.Step = "confirm"
			pending.Question = buildConfirmQuestion(pending, addresses, language)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return
		} else if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			state := &llm.PendingState{
				Action:        "call_taxi",
				Step:          "ask_destination",
				MissingFields: []string{"to_address"},
				Question:      msg,
			}
			h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
	}

	if taxiIntent {
		label := customLabelHint
		if label == "" && homeIntent != "to" {
			label = detectCustomHomeLabel(transcript, addresses)
		}
		if label != "" {
			homeIntent = ""
		}
		if label != "" {
			h.clearConversationState(user.ID)
			role := ""
			if explicitFromIntent(transcript) {
				role = "from"
			} else if explicitToIntentCustom(transcript) {
				role = "to"
			} else if hasLocation {
				role = "to"
			}
			if role == "" {
				role = "to"
			}
			if hasAddressLabel(addresses, label) {
				if role == "from" {
					h.setConversationState(user.ID, &llm.PendingState{
						Question:        askDestinationMessage(language),
						MissingFields:   []string{"to_address"},
						Action:          "call_taxi",
						AddressTypeFrom: "label:" + label,
						CustomLabel:     label,
						CustomRole:      "from",
						Step:            "ask_destination",
					})
					h.appendHistory(user.ID, []llm.Message{
						{Role: "user", Content: transcript},
						{Role: "assistant", Content: askDestinationMessage(language)},
					})
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    askDestinationMessage(language),
					})
					return
				}
				state := &llm.PendingState{
					Question:      askPickupMessage(language),
					MissingFields: []string{"from_address"},
					Action:        "call_taxi",
					AddressTypeTo: "label:" + label,
					CustomLabel:   label,
					CustomRole:    "to",
					Step:          "ask_pickup",
				}
				if hasLocation && h.applyCurrentLocation(state, addresses, currentAddr, currentLat, currentLng, language) {
					h.setConversationState(user.ID, state)
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    state.Question,
					})
					return
				}
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: askPickupMessage(language)},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    askPickupMessage(language),
				})
				return
			}
			state := &llm.PendingState{
				Question:    askAddressLabelMessage(language, label),
				Action:      "call_taxi",
				Step:        "ask_custom_address",
				CustomLabel: label,
				CustomRole:  role,
			}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
	}
	if taxiIntent && !hasLocation && isAmbiguousHome(transcript) {
		h.clearConversationState(user.ID)
		state := &llm.PendingState{
			Question: "Տունը ելակետն է՞, թե՞ գնալու հասցեն։",
			Action:   "call_taxi",
			Step:     "clarify_home_role",
		}
		h.setConversationState(user.ID, state)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: state.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    state.Question,
		})
		return
	}
	if taxiIntent && homeIntent == "to" {
		h.clearConversationState(user.ID)
		if hasAddressType(addresses, "home") {
			state := &llm.PendingState{
				Action:        "call_taxi",
				AddressTypeTo: "home",
				Step:          "ask_pickup",
			}
			if hasLocation && h.applyCurrentLocation(state, addresses, currentAddr, currentLat, currentLng, language) {
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			state.Question = askPickupMessage(language)
			state.MissingFields = []string{"from_address"}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
		state := &llm.PendingState{
			Question:      updateAddressQuestion(language, "home"),
			MissingFields: []string{"to_address:home"},
			Action:        "call_taxi",
			AddressTypeTo: "home",
			Step:          "ask_home_address",
		}
		h.setConversationState(user.ID, state)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: state.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    state.Question,
		})
		return
	}
	if pending == nil {
		if homeIntent != "" && !hasAddressType(addresses, "home") {
			state := &llm.PendingState{
				Question: updateAddressQuestion(language, "home"),
				Action:   "call_taxi",
				Step:     "ask_home_address",
			}
			if homeIntent == "to" {
				state.MissingFields = []string{"to_address:home"}
				state.AddressTypeTo = "home"
			} else {
				state.MissingFields = []string{"from_address:home"}
				state.AddressTypeFrom = "home"
			}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
		if homeIntent == "from" && hasAddressType(addresses, "home") {
			h.setConversationState(user.ID, &llm.PendingState{
				Question:        askDestinationMessage(language),
				MissingFields:   []string{"to_address"},
				Action:          "call_taxi",
				AddressTypeFrom: "home",
				Step:            "ask_destination",
			})
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: askDestinationMessage(language)},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    askDestinationMessage(language),
			})
			return
		}
		if homeIntent == "to" && hasAddressType(addresses, "home") {
			state := &llm.PendingState{
				Action:        "call_taxi",
				AddressTypeTo: "home",
				Step:          "ask_pickup",
			}
			if !h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language) {
				state.Question = askPickupMessage(language)
				state.MissingFields = []string{"from_address"}
			}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
	}

	if pending != nil {
		if h.handlePendingConversation(c, ctx, user, transcript, requestID, pending, addresses, history, currentAddr, currentLat, currentLng, hasLocation, language) {
			return
		}
	}
	if pending != nil && pending.Action == "await_intent" {
		if taxiIntent {
			h.clearConversationState(user.ID)
			pending = nil
		} else {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: clarifyIntentMessage(language)},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    clarifyIntentMessage(language),
			})
			return
		}
	}
	if pending != nil && pending.Action == "offer_taxi" {
		if isConfirmIntent(transcript) {
			state := &llm.PendingState{
				Action: "call_taxi",
				Step:   "ask_pickup",
			}
			if hasLocation && h.applyCurrentLocation(state, addresses, currentAddr, currentLat, currentLng, language) {
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			state.Question = askPickupMessage(language)
			state.MissingFields = []string{"from_address"}
			h.setConversationState(user.ID, state)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: state.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return
		}
		if isDeclineIntent(transcript) {
			h.clearConversationState(user.ID)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: okMessage(language)},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "reply_user",
				"message":    okMessage(language),
			})
			return
		}
	}
	if pending != nil && pending.Action == "call_taxi" && pending.Step == "" {
		if len(pending.MissingFields) == 0 && pending.Question != "" {
			pending.MissingFields = inferMissingFields(pending.Question)
		}
		if len(pending.MissingFields) > 0 {
			fromAddr, toAddr, state, err := h.applyPendingAnswer(user.ID, pending, transcript, currentAddr, currentLat, currentLng, hasLocation, language, true)
			if err == nil {
				if state != nil {
					h.setConversationState(user.ID, state)
					h.appendHistory(user.ID, []llm.Message{
						{Role: "user", Content: transcript},
						{Role: "assistant", Content: state.Question},
					})
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    state.Question,
					})
					return
				}

				if addressesEqual(fromAddr, toAddr) {
					pending.Step = "ask_destination"
					pending.ToAddress = ""
					pending.Question = sameAddressMessage(language)
					pending.MissingFields = []string{"to_address"}
					h.setConversationState(user.ID, pending)
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    pending.Question,
					})
					return
				}

				if addressesEqual(fromAddr, toAddr) {
					pending.Step = "ask_destination"
					pending.ToAddress = ""
					pending.Question = sameAddressMessage(language)
					pending.MissingFields = []string{"to_address"}
					h.setConversationState(user.ID, pending)
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    pending.Question,
					})
					return
				}

				result, err := h.taxi.CallTaxi(ctx, fromAddr, toAddr)
				if err != nil {
					c.JSON(http.StatusBadGateway, gin.H{"error": "taxi provider error"})
					return
				}

				if err := h.createTaxiOrder(user, fromAddr, toAddr, result.OrderNumber, requestID, transcript, language, result.ETA); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store order"})
					return
				}

				h.clearConversationState(user.ID)

				c.JSON(http.StatusOK, gin.H{
					"status":       "success",
					"request_id":   requestID,
					"transcript":   transcript,
					"action":       "call_taxi",
					"message":      taxiOnTheWayMessage(language),
					"order_number": result.OrderNumber,
					"eta":          result.ETA,
				})
				return
			}
		}
	}
	if pending == nil && !taxiIntent && !isQuestionLike(transcript) {
		h.setConversationState(user.ID, &llm.PendingState{
			Action:   "await_intent",
			Question: clarifyIntentMessage(language),
		})
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: clarifyIntentMessage(language)},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    clarifyIntentMessage(language),
		})
		return
	}

	decision, err := h.llm.Decide(ctx, llm.Input{
		Transcript:   transcript,
		UserPhone:    user.Phone,
		Addresses:    mapAddressContext(addresses),
		Pending:      pending,
		History:      history,
		ForceNonTaxi: isQuestionLike(transcript) && !taxiIntent,
		Language:     language,
	})
	if err != nil {
		log.Printf("LLM error: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to understand request"})
		return
	}
	decisionDebug := buildDecisionDebug(decision)
	if normalizedDebug := h.getDebug(user.ID); normalizedDebug != "" {
		decisionDebug = normalizedDebug + " | " + decisionDebug
	}
	h.setDebug(user.ID, decisionDebug)

	response := gin.H{
		"status":     "success",
		"request_id": requestID,
		"transcript": transcript,
		"action":     decision.Action,
		"message":    decision.Message,
	}
	if msg, _ := response["message"].(string); strings.TrimSpace(msg) == "" {
		switch decision.Action {
		case "ask_clarification":
			response["message"] = repeatMessage(language)
		case "call_taxi":
			response["message"] = taxiOnTheWayMessage(language)
		case "reply_user":
			response["message"] = offerTaxiQuestion(language)
		default:
			response["message"] = repeatMessage(language)
		}
	}

	switch decision.Action {
	case "call_taxi":
		if !explicitFromIntent(transcript) {
			decision.FromAddress = ""
			decision.AddressTypeFrom = ""
		}
		if !explicitToIntent(transcript) && (pending == nil || pending.AddressTypeTo == "") {
			decision.ToAddress = ""
			decision.AddressTypeTo = ""
		}
		pendingState := &llm.PendingState{
			Action:          "call_taxi",
			FromAddress:     decision.FromAddress,
			ToAddress:       decision.ToAddress,
			AddressTypeFrom: decision.AddressTypeFrom,
			AddressTypeTo:   decision.AddressTypeTo,
		}
		if decision.FromAddress == "" && decision.AddressTypeFrom == "" {
			pendingState.Step = "ask_pickup"
			if hasLocation && h.applyCurrentLocation(pendingState, addresses, currentAddr, currentLat, currentLng, language) {
				h.setConversationState(user.ID, pendingState)
				response["action"] = "ask_clarification"
				response["message"] = pendingState.Question
				c.JSON(http.StatusOK, response)
				return
			}
			pendingState.Question = askPickupMessage(language)
			h.setConversationState(user.ID, pendingState)
			response["action"] = "ask_clarification"
			response["message"] = pendingState.Question
			c.JSON(http.StatusOK, response)
			return
		}
		if decision.ToAddress == "" && decision.AddressTypeTo == "" {
			pendingState.Step = "ask_destination"
			pendingState.Question = askDestinationMessage(language)
			h.setConversationState(user.ID, pendingState)
			response["action"] = "ask_clarification"
			response["message"] = pendingState.Question
			c.JSON(http.StatusOK, response)
			return
		}
		pendingState.Step = "confirm"
		pendingState.Question = buildConfirmQuestion(pendingState, addresses, language)
		h.setConversationState(user.ID, pendingState)
		response["action"] = "ask_clarification"
		response["message"] = pendingState.Question
		c.JSON(http.StatusOK, response)
		return
	case "save_address":
		if decision.SaveAddress == nil || decision.SaveAddress.Address == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid address data"})
			return
		}

		if err := h.saveAddress(user.ID, *decision.SaveAddress); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		if pending != nil && pending.Action == "call_taxi" {
			addresses, err = h.listAddresses(user.ID)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load addresses"})
				return
			}
			decisionFromPending := llm.Decision{
				Action:          "call_taxi",
				FromAddress:     pending.FromAddress,
				ToAddress:       pending.ToAddress,
				AddressTypeFrom: pending.AddressTypeFrom,
				AddressTypeTo:   pending.AddressTypeTo,
			}
			fromAddress, toAddress, _, err := h.resolveAddresses(addresses, decisionFromPending, language)
			if err != nil {
				h.setConversationState(user.ID, &llm.PendingState{
					Question:        err.Error(),
					MissingFields:   []string{"from_address", "to_address"},
					Action:          "call_taxi",
					FromAddress:     pending.FromAddress,
					ToAddress:       pending.ToAddress,
					AddressTypeFrom: pending.AddressTypeFrom,
					AddressTypeTo:   pending.AddressTypeTo,
				})
				response["action"] = "ask_clarification"
				response["message"] = err.Error()
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: err.Error()},
				})
				c.JSON(http.StatusOK, response)
				return
			}

			result, err := h.taxi.CallTaxi(ctx, fromAddress, toAddress)
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": "taxi provider error"})
				return
			}

			if err := h.createTaxiOrder(user, fromAddress, toAddress, result.OrderNumber, requestID, transcript, language, result.ETA); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store order"})
				return
			}

			response["action"] = "call_taxi"
			response["order_number"] = result.OrderNumber
			response["eta"] = result.ETA
			response["message"] = taxiOnTheWayMessage(language)
		}

		h.clearConversationState(user.ID)
	case "ask_clarification":
		if pending == nil && taxiIntent && !isQuestionLike(transcript) {
			// Try to resolve destination immediately and present choices/confirm.
			if _, _, _, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true); len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   candidates,
					Question:     buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			if addr, lat, lng, _, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, false); err == nil && strings.TrimSpace(addr) != "" {
				state := &llm.PendingState{
					Action:    "call_taxi",
					ToAddress: addr,
					ToLat:     lat,
					ToLng:     lng,
					Step:      "confirm",
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				state.Question = buildConfirmQuestion(state, addresses, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
		}

		if hasLocation && (len(decision.MissingFields) > 0 || decision.AddressTypeFrom == "" && decision.FromAddress == "") {
			filtered := decision.MissingFields[:0]
			for _, field := range decision.MissingFields {
				if strings.HasPrefix(field, "from_address") {
					continue
				}
				filtered = append(filtered, field)
			}
			decision.MissingFields = filtered
			if strings.TrimSpace(decision.FromAddress) == "" {
				decision.FromAddress = currentAddr
				decision.AddressTypeFrom = ""
			}
		}
		if pending == nil && taxiIntent && !isQuestionLike(transcript) {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   candidates,
					Question:     buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			if err == nil && strings.TrimSpace(addr) != "" {
				state := &llm.PendingState{
					Action:    "call_taxi",
					ToAddress: addr,
					ToLat:     lat,
					ToLng:     lng,
					Step:      "confirm",
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				state.Question = buildConfirmQuestion(state, addresses, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			if err != nil && !errors.Is(err, errAmbiguousLocation) {
				msg := locationNotFoundMessage(language)
				if errors.Is(err, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: msg},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return
			}
		}
		if pending != nil && pending.Action == "call_taxi" && len(pending.MissingFields) > 0 {
			fromAddr, toAddr, state, err := h.applyPendingAnswer(user.ID, pending, transcript, currentAddr, currentLat, currentLng, hasLocation, language, true)
			if err == nil {
				if state != nil {
					h.setConversationState(user.ID, state)
					h.appendHistory(user.ID, []llm.Message{
						{Role: "user", Content: transcript},
						{Role: "assistant", Content: state.Question},
					})
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    state.Question,
					})
					return
				}

				result, err := h.taxi.CallTaxi(ctx, fromAddr, toAddr)
				if err != nil {
					c.JSON(http.StatusBadGateway, gin.H{"error": "taxi provider error"})
					return
				}

				if err := h.createTaxiOrder(user, fromAddr, toAddr, result.OrderNumber, requestID, transcript, language, result.ETA); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store order"})
					return
				}

				h.clearConversationState(user.ID)

				response["action"] = "call_taxi"
				response["order_number"] = result.OrderNumber
				response["eta"] = result.ETA
				response["message"] = taxiOnTheWayMessage(language)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: response["message"].(string)},
				})
				c.JSON(http.StatusOK, response)
				return
			}
		}
		if pending == nil && taxiIntent && !isQuestionLike(transcript) {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   candidates,
					Question:     buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
			if err == nil && strings.TrimSpace(addr) != "" {
				state := &llm.PendingState{
					Action:    "call_taxi",
					ToAddress: addr,
					ToLat:     lat,
					ToLng:     lng,
					Step:      "confirm",
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				state.Question = buildConfirmQuestion(state, addresses, language)
				h.setConversationState(user.ID, state)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: state.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return
			}
		}

		missingFields := decision.MissingFields
		if hasLocation {
			filtered := make([]string, 0, len(missingFields))
			for _, field := range missingFields {
				if strings.HasPrefix(field, "from_address") {
					continue
				}
				filtered = append(filtered, field)
			}
			missingFields = filtered
		}

		state := &llm.PendingState{
			Question:      decision.Message,
			MissingFields: missingFields,
			Action:        "call_taxi",
		}
		if pending != nil {
			state.Action = pending.Action
			state.FromAddress = pending.FromAddress
			state.ToAddress = pending.ToAddress
			state.AddressTypeFrom = pending.AddressTypeFrom
			state.AddressTypeTo = pending.AddressTypeTo
			state.CustomLabel = pending.CustomLabel
			state.CustomRole = pending.CustomRole
			state.PlaceType = pending.PlaceType
		}
		if hasLocation {
			h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
			if len(state.MissingFields) > 0 {
				filtered := make([]string, 0, len(state.MissingFields))
				for _, field := range state.MissingFields {
					if strings.HasPrefix(field, "from_address") {
						continue
					}
					filtered = append(filtered, field)
				}
				state.MissingFields = filtered
			}
		}
		if len(state.MissingFields) == 0 && strings.TrimSpace(state.Question) != "" {
			state.MissingFields = inferMissingFields(state.Question)
		}
		if len(state.MissingFields) == 0 {
			if state.ToAddress == "" && state.AddressTypeTo == "" {
				state.Step = "ask_destination"
				state.Question = askDestinationMessage(language)
				state.MissingFields = []string{"to_address"}
			} else {
				state.Step = "confirm"
				state.Question = buildConfirmQuestion(state, addresses, language)
			}
		} else {
			if strings.HasPrefix(state.MissingFields[0], "from_address") {
				state.Step = "ask_pickup"
			} else if strings.HasPrefix(state.MissingFields[0], "to_address") {
				state.Step = "ask_destination"
			}
		}
		if state.Question == "" && len(state.MissingFields) > 0 {
			if strings.HasPrefix(state.MissingFields[0], "from_address") {
				state.Question = missingAddressMessage(language, state.AddressTypeFrom, "from")
			} else {
				state.Question = missingAddressMessage(language, state.AddressTypeTo, "to")
			}
		}
		h.setConversationState(user.ID, state)
	case "list_addresses":
		response["addresses"] = addresses
	case "set_default_address":
		if decision.AddressTypeFrom == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "address type required"})
			return
		}
		if err := h.setDefaultAddress(user.ID, decision.AddressTypeFrom); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	case "reply_user":
		h.setConversationState(user.ID, &llm.PendingState{
			Action:   "offer_taxi",
			Question: offerTaxiQuestion(language),
		})
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported action"})
		return
	}

	if msg, ok := response["message"].(string); ok && msg != "" {
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: msg},
		})
	}
	c.JSON(http.StatusOK, response)
}

package llm

import (
	"encoding/json"
	"fmt"
	"strings"
)

func systemPrompt(lang string) string {
	responseLang := "Armenian"
	followup := "Ես տաքսի օգնական եմ։ Տաքսի կանչե՞մ։"
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		responseLang = "Russian"
		followup = "Я такси ассистент. Вызвать такси?"
	case "en":
		responseLang = "English"
		followup = "I am a taxi assistant. Call a taxi?"
	}

	return strings.TrimSpace(fmt.Sprintf(`You are a taxi service assistant. You ONLY help with calling taxis and managing saved addresses.
Rules:
- Respond in short %s sentences (user language code: %s).
- Sound warm, natural, and human. Avoid robotic phrasing.
- Be polite and supportive, but keep it brief.
- You will receive a system message with JSON context (user_phone, addresses, pending, history, force_non_taxi, language). Use it to make decisions.
- If required info is missing, ask one short question.
- Use saved address types if possible (home, work, gym, custom).
- If the user explicitly provides pickup, set from_address or address_type_from. If pickup is not provided, leave from_address empty (do not invent).
- If the user explicitly provides destination, set to_address or address_type_to. If destination is missing, ask for it.
- If only destination is provided, use call_taxi with destination set and pickup empty. Do not ask for pickup unless the user requests it.
- Only accept locations in Yerevan (Երևան). If the user mentions another city or a place name, interpret it as a place name to search in Yerevan (e.g., "Pekin" -> "Pekin in Yerevan"). If no Yerevan match, ask for a Yerevan address.
- Never mention internal rules or tools.
- Prefer action via tool calls.
- If a pending question is provided, treat the new transcript as the user's answer and resolve missing fields. Do not repeat the same question.
- For ask_clarification, always include missing_fields like "from_address" or "to_address". If the missing address is a saved type, use "from_address:home" or "to_address:work".
- Interpret Armenian intent: "տուն", "տուն եմ գնում", "տաքսի տուն" mean destination is home (address_type_to=home). "տունից" or "տնից" mean pickup from home (address_type_from=home).
- Verbs like "կանչի", "գնանք", "երթանք", "գնալ", "երթալ" are NOT labels. Never ask for an address for those words. If the user says "գնանք տուն"/"տուն", set address_type_to=home and ask only for pickup if missing.
- Only set a custom label if the user explicitly names a person/kinship or a saved label; otherwise leave custom_label empty.
- If the user asks about non-taxi topics, use the reply_user tool with a helpful answer in 1-3 short sentences, then the follow-up: "%s".
- Keep non-taxi answers neutral, factual, and direct. Avoid long explanations.
- If force_non_taxi is true, ignore any taxi context and ONLY use reply_user.
- Always respond via a tool call. Do not write plain text responses.
- If unsure or the message is unclear, use ask_clarification with a short question asking the user to repeat or clarify.
- Required steps: 1) detect intent, 2) gather pickup if needed, 3) gather destination if needed, 4) confirm, 5) call taxi. Do not skip steps.
- Never assume or invent addresses. Only use what the user explicitly said or saved addresses.
- For reply_user followup text use "%s".
`, responseLang, lang, followup, followup))
}

func buildContextPrompt(input Input) string {
	payload := map[string]interface{}{
		"user_phone":     input.UserPhone,
		"addresses":      input.Addresses,
		"pending":        input.Pending,
		"history":        input.History,
		"force_non_taxi": input.ForceNonTaxi,
		"language":       input.Language,
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func toolDefinitions() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "call_taxi",
				"description": "Call a taxi with resolved from/to addresses or address types.",
				"parameters": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"from_address":      map[string]string{"type": "string"},
						"to_address":        map[string]string{"type": "string"},
						"address_type_from": map[string]string{"type": "string"},
						"address_type_to":   map[string]string{"type": "string"},
						"message":           map[string]string{"type": "string"},
					},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "save_address",
				"description": "Save a user address.",
				"parameters": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"type":       map[string]string{"type": "string"},
						"label":      map[string]string{"type": "string"},
						"address":    map[string]string{"type": "string"},
						"is_default": map[string]string{"type": "boolean"},
						"message":    map[string]string{"type": "string"},
					},
					"required": []string{"type", "address"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "ask_clarification",
				"description": "Ask a short clarification question for missing data.",
				"parameters": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"question": map[string]string{"type": "string"},
						"missing_fields": map[string]interface{}{
							"type":  "array",
							"items": map[string]string{"type": "string"},
						},
					},
					"required": []string{"question", "missing_fields"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "list_addresses",
				"description": "Request to list saved addresses.",
				"parameters": map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "set_default_address",
				"description": "Set default address type.",
				"parameters": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"type":    map[string]string{"type": "string"},
						"message": map[string]string{"type": "string"},
					},
					"required": []string{"type"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "reply_user",
				"description": "Reply to user when no taxi action is needed.",
				"parameters": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"answer":   map[string]string{"type": "string"},
						"followup": map[string]string{"type": "string"},
					},
					"required": []string{"answer", "followup"},
				},
			},
		},
	}
}

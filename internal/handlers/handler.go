package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"taxi-ai-backend/internal/config"
	"taxi-ai-backend/internal/db"
	"taxi-ai-backend/internal/lang"
	"taxi-ai-backend/internal/models"
	"taxi-ai-backend/internal/services/ids"
	"taxi-ai-backend/internal/services/llm"
	"taxi-ai-backend/internal/services/maps"
	"taxi-ai-backend/internal/services/stt"
	"taxi-ai-backend/internal/services/taxi"
)

type Handler struct {
	cfg   config.Config
	store *db.Store
	redis *redis.Client
	stt   stt.Client
	llm   llm.Client
	taxi  taxi.Client
	maps  maps.Client
	wsHub *wsHub
}

var errAmbiguousLocation = errors.New("ambiguous location")
var errOutsideServiceArea = errors.New("outside service area")

var locationStopTokens = map[string]struct{}{
	"street": {}, "st": {}, "avenue": {}, "ave": {}, "road": {}, "rd": {}, "boulevard": {}, "blvd": {},
	"lane": {}, "ln": {}, "drive": {}, "dr": {}, "square": {}, "sq": {}, "district": {}, "microdistrict": {},
	"quarter": {}, "block": {}, "city": {},
	"supermarket": {}, "market": {}, "grocery": {}, "store": {}, "shop": {}, "mart": {}, "hypermarket": {},
	"pharmacy": {}, "drugstore": {}, "hospital": {}, "clinic": {}, "medical": {},
	"gas": {}, "fuel": {}, "petrol": {}, "gasstation": {}, "gas_station": {},
	"bank": {}, "school": {}, "airport": {}, "cafe": {}, "coffee": {}, "restaurant": {}, "bar": {}, "pub": {}, "mall": {},
	"улица": {}, "ул": {}, "проспект": {}, "просп": {}, "проезд": {}, "переулок": {}, "площадь": {},
	"пл": {}, "бульвар": {}, "шоссе": {}, "микрорайон": {}, "район": {}, "квартал": {}, "город": {},
	"супермаркет": {}, "магазин": {}, "продуктовый": {}, "маркет": {}, "гипермаркет": {}, "аптека": {},
	"больница": {}, "клиника": {}, "бензин": {}, "заправка": {}, "банк": {}, "школа": {}, "аэропорт": {},
	"кафе": {}, "кофейня": {}, "ресторан": {}, "бар": {}, "паб": {}, "тц": {},
	"փողոց": {}, "պողոտա": {}, "նրբանցք": {}, "փակուղի": {}, "հրապարակ": {}, "մասիվ": {}, "թաղամաս": {},
	"շրջան": {}, "քաղաք": {},
	"սուպերմարկետ": {}, "սուպեր": {}, "խանութ": {}, "մարկետ": {}, "մթերք": {}, "մթերային": {}, "դեղատուն": {},
	"հիվանդանոց": {}, "կլինիկա": {}, "բենզալցակայան": {}, "գազալցակայան": {}, "բանկ": {}, "դպրոց": {},
	"օդանավակայան": {}, "սրճարան": {}, "կաֆե": {}, "ռեստորան": {}, "բար": {}, "սուպերմարկետներ": {},
	"poghots": {}, "poghota": {}, "pogh": {},
	"yerevan": {}, "erevan": {}, "erivan": {}, "armenia": {}, "hayastan": {}, "հայաստան": {},
	"երևան": {}, "երեվան": {}, "երեւան": {},
}

type RequestLocation struct {
	Lat      float64
	Lng      float64
	Provided bool
}

type storedLocation struct {
	Lat       float64 `json:"lat"`
	Lng       float64 `json:"lng"`
	UpdatedAt int64   `json:"updated_at"`
}

var locationVerboseOnce sync.Once
var locationVerboseEnabled bool

func isLocationVerbose() bool {
	locationVerboseOnce.Do(func() {
		locationVerboseEnabled = parseEnvBool("LOCATION_VERBOSE") || parseEnvBool("LOG_VERBOSE") || parseEnvBool("DEBUG_LOCATIONS")
	})
	return locationVerboseEnabled
}

func parseEnvBool(key string) bool {
	val := strings.TrimSpace(os.Getenv(key))
	if val == "" {
		return false
	}
	switch strings.ToLower(val) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

func New(cfg config.Config, store *db.Store, redisClient *redis.Client, sttClient stt.Client, llmClient llm.Client, taxiClient taxi.Client, mapsClient maps.Client) *Handler {
	if strings.TrimSpace(cfg.CustomNameListPath) != "" {
		setCustomNamesPath(cfg.CustomNameListPath)
	}
	ensureCustomNamesLoaded()
	return &Handler{
		cfg:   cfg,
		store: store,
		redis: redisClient,
		stt:   sttClient,
		llm:   llmClient,
		taxi:  taxiClient,
		maps:  mapsClient,
		wsHub: newWSHub(),
	}
}

func (h *Handler) RegisterRoutes(router *gin.Engine) {
	router.Use(corsMiddleware())
	router.Use(h.authMiddleware())
	router.Use(h.responseEventMiddleware())

	router.GET("/", h.homeHandler)
	router.StaticFile("/openapi.yaml", "./openapi.yaml")
	router.StaticFile("/app", "./web/index.html")
	router.GET("/health", h.healthHandler)
	router.GET("/ws", h.wsHandler)
	router.GET("/api/ws", h.wsHandler)
	router.POST("/api/voice", h.voiceHandler)
	router.POST("/api/text", h.textHandler)
	router.POST("/api/address", h.addressHandler)
	router.POST("/api/reset", h.resetHandler)
	router.GET("/api/debug/:phone", h.debugHandler)
	router.POST("/api/webhooks/xosum", h.xosumWebhookHandler)
	router.GET("/api/transcription/:docId", h.transcriptionStatusHandler)
	router.GET("/api/user/:phone", h.getUserHandler)
	if h.cfg.AllowTestSeed {
		router.POST("/api/test/seed", h.seedHandler)
	}
}

func setCustomNamesPath(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	customNamesPath = path
}

func ensureCustomNamesLoaded() {
	customNamesOnce.Do(func() {
		tokens, err := loadCustomNameTokens(customNamesPath)
		if err != nil {
			log.Printf("Custom name list not loaded: %v", err)
			return
		}
		for token := range tokens {
			customNameTokens[token] = struct{}{}
		}
	})
}

func ensureYerevanLocationsLoaded() {
	yerevanLocationsOnce.Do(func() {
		tokens, err := loadYerevanLocationTokens(yerevanLocationsPath)
		if err != nil {
			log.Printf("Yerevan locations list not loaded: %v", err)
			return
		}
		for token, queries := range tokens {
			yerevanLocationTokens[token] = appendUnique(yerevanLocationTokens[token], queries...)
		}
	})
}

func loadCustomNameTokens(path string) (map[string]struct{}, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	tokens := map[string]struct{}{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		token := normalizeText(line)
		if token == "" {
			continue
		}
		tokens[token] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return tokens, nil
}

func loadYerevanLocationTokens(path string) (map[string][]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	tokens := map[string][]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) < 2 {
			continue
		}
		name := normalizeText(parts[0])
		if name == "" {
			continue
		}
		queryPart := strings.TrimSpace(parts[1])
		if queryPart == "" {
			continue
		}
		queries := strings.Split(queryPart, "|")
		tokens[name] = appendUnique(tokens[name], queries...)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return tokens, nil
}

var customLabelTokens = map[string]struct{}{
	"արամ": {}, "արման": {}, "կարեն": {}, "սևակ": {}, "սեւակ": {}, "գագիկ": {}, "նարեկ": {}, "արմեն": {},
	"արտուր": {}, "տիգրան": {}, "համլետ": {}, "վարդան": {}, "անի": {}, "աննա": {}, "մարի": {}, "մարիա": {},
	"սոնա": {}, "լիլիթ": {}, "լիլիտ": {}, "դավիթ": {}, "սամվել": {}, "սասուն": {}, "հովհաննես": {},
	"արսեն": {}, "աշոտ": {}, "հայկ": {}, "վազգեն": {}, "սուրեն": {},
	"գևորգ": {}, "գեւորգ": {}, "հակոբ": {}, "ղազար": {}, "վահան": {}, "վահագն": {}, "ռուբեն": {}, "ռոբերտ": {},
	"լևոն": {}, "լեւոն": {}, "դանիել": {}, "միքայել": {}, "ռաֆայել": {}, "ռաֆիկ": {}, "մհեր": {}, "աշոտիկ": {},
	"անահիտ": {}, "գայանե": {}, "հասմիկ": {}, "նարե": {}, "նունե": {}, "մանե": {}, "նաիրա": {}, "արմինե": {},
	"լուսինե": {}, "լուսինէ": {}, "լուսին": {}, "տաթև": {}, "տաթեւ": {}, "լիլյա": {}, "լիանա": {}, "իննա": {},
	"մարիամ": {}, "էմմա": {}, "սիրանուշ": {}, "քրիստինե": {}, "կարինե": {}, "վիկտորյա": {},
	"եղբայր": {}, "եղբայրս": {}, "եղբորս": {}, "քույր": {}, "քույրս": {}, "քույրիկ": {}, "մայր": {}, "մայրիկ": {},
	"մամա": {}, "հայր": {}, "հայրիկ": {}, "պապա": {}, "տատ": {}, "պապ": {}, "տատիկ": {}, "պապիկ": {},
	"քեռի": {}, "քեռուս": {}, "մորաքույր": {}, "հորաքույր": {}, "հորեղբայր": {}, "մորեղբայր": {},
	"ընկեր": {}, "ընկերուհի": {}, "ընկերոջ": {}, "ընկերուհու": {}, "զուգընկեր": {}, "զույգ": {},
	"կին": {}, "ամուսին": {}, "ամուսինս": {}, "կինս": {}, "տղաս": {}, "աղջիկս": {}, "որդի": {}, "դուստր": {},
	"aram": {}, "arman": {}, "karen": {}, "sevak": {}, "gagik": {}, "narek": {}, "armen": {}, "artur": {},
	"tigran": {}, "hamlet": {}, "vardan": {}, "ani": {}, "anna": {}, "mari": {}, "maria": {}, "sona": {},
	"lilit": {}, "lilith": {}, "davit": {}, "david": {}, "samvel": {}, "sasun": {}, "hovhannes": {},
	"arsen": {}, "ashot": {}, "hayk": {}, "vazgen": {}, "suren": {}, "gevorg": {}, "hakob": {}, "vahan": {},
	"vahagn": {}, "ruben": {}, "robert": {}, "levon": {}, "daniel": {}, "mikayel": {}, "rafael": {}, "mher": {},
	"anahit": {}, "gayane": {}, "hasmik": {}, "nare": {}, "nune": {}, "mane": {}, "naira": {}, "armine": {},
	"lusine": {}, "tatev": {}, "liana": {}, "inna": {}, "mariam": {}, "emma": {}, "siranush": {}, "karine": {},
	"brother": {}, "sister": {}, "mom": {}, "mother": {}, "dad": {}, "father": {}, "aunt": {}, "uncle": {},
	"grandma": {}, "grandpa": {}, "friend": {}, "cousin": {}, "wife": {}, "husband": {}, "son": {}, "daughter": {},
}

func isLikelyCustomLabel(label string, addresses []models.Address) bool {
	if hasAddressLabel(addresses, label) {
		return true
	}
	text := normalizeText(label)
	if text == "" {
		return false
	}
	ensureCustomNamesLoaded()
	if _, ok := customNameTokens[text]; ok {
		return true
	}
	words := strings.Fields(text)
	for _, word := range words {
		base := stripGenitiveSuffix(word)
		if kin := canonicalKinshipLabel(base); kin != "" {
			return true
		}
		if _, blocked := nonNameTokens[word]; blocked {
			return false
		}
		if _, ok := customLabelTokens[word]; ok {
			return true
		}
		if _, ok := customNameTokens[word]; ok {
			return true
		}
		if base != word {
			if _, ok := customLabelTokens[base]; ok {
				return true
			}
			if _, ok := customNameTokens[base]; ok {
				return true
			}
		}
	}
	return false
}

func stripGenitiveSuffix(word string) string {
	if word == "" {
		return word
	}
	armenianSuffixes := []string{"ենց", "անց", "յի", "յու", "ին", "ի", "ու"}
	for _, suffix := range armenianSuffixes {
		if strings.HasSuffix(word, suffix) && len(word) > len(suffix)+1 {
			return strings.TrimSuffix(word, suffix)
		}
	}
	if strings.HasSuffix(word, "'s") && len(word) > 2 {
		return strings.TrimSuffix(word, "'s")
	}
	latinSuffixes := []string{"ents", "ants", "enc", "anc", "in", "i"}
	for _, suffix := range latinSuffixes {
		if strings.HasSuffix(word, suffix) && len(word) > len(suffix)+1 {
			return strings.TrimSuffix(word, suffix)
		}
	}
	return word
}

func looksLikeArmenianName(text string) bool {
	if !containsArmenian(text) {
		return false
	}
	if _, blocked := nonNameTokens[text]; blocked {
		return false
	}
	words := strings.Fields(text)
	if len(words) == 0 || len(words) > 2 {
		return false
	}
	for _, word := range words {
		if _, blocked := nonNameTokens[word]; blocked {
			return false
		}
		if hasDigits(word) {
			return false
		}
		if utf8.RuneCountInString(word) < 3 {
			return false
		}
		if !isMostlyArmenian(word) {
			return false
		}
	}
	return true
}

func hasDigits(word string) bool {
	for _, r := range word {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isMostlyArmenian(word string) bool {
	for _, r := range word {
		if unicode.IsLetter(r) && !unicode.In(r, unicode.Armenian) {
			return false
		}
	}
	return true
}

func detectCustomHomeLabel(transcript string, addresses []models.Address) string {
	text := normalizeText(transcript)
	if text == "" || (!strings.Contains(text, "տուն") && !strings.Contains(text, "tun")) {
		return ""
	}
	// Clear home intent when a custom label is present.
	words := strings.Fields(text)
	if len(words) < 2 {
		return ""
	}
	stopwords := map[string]struct{}{
		"տուն": {}, "տունը": {}, "տան": {}, "տնից": {}, "տանից": {}, "tun": {},
		"իմ": {}, "դեպի": {}, "մոտակա": {}, "տաքսի": {}, "կանչիր": {}, "կանչել": {}, "կանչեք": {}, "կանչի": {},
		"մի": {}, "հատ": {}, "էլ": {}, "քեզ": {}, "ձեզ": {}, "հետ": {}, "ամ": {}, "երթանք": {},
		"գնանք": {}, "գնալ": {}, "գնա": {}, "գնալու": {}, "գնացող": {}, "երթալ": {}, "երթա": {}, "երթալու": {}, "երթեք": {}, "գնացեք": {},
		"gnaq": {}, "gnanq": {}, "gnank": {}, "gnal": {}, "gnac": {}, "gnalu": {}, "ertank": {}, "ertal": {}, "depi": {},
		"ախր": {}, "արի": {}, "հապլա": {}, "ապլա": {}, "հիմա": {},
	}
	for i := len(words) - 1; i >= 0; i-- {
		if words[i] == "տուն" || words[i] == "տունը" || words[i] == "tun" {
			if i == 0 {
				return ""
			}
			if _, skip := stopwords[words[i-1]]; skip {
				return ""
			}
			labelWords := make([]string, 0, 2)
			for j := i - 1; j >= 0; j-- {
				if _, skip := stopwords[words[j]]; skip {
					break
				}
				base := stripPossessiveName(words[j])
				if kin := canonicalKinshipLabel(base); kin != "" {
					base = kin
				}
				if base == "" {
					break
				}
				labelWords = append([]string{base}, labelWords...)
				if len(labelWords) >= 2 {
					break
				}
			}
			if len(labelWords) == 0 {
				return ""
			}
			label := strings.Join(labelWords, " ")
			if label == "" {
				return ""
			}
			if isNonNameLabel(label) {
				return ""
			}
			if !isLikelyCustomLabel(label, addresses) {
				return ""
			}
			return label
		}
	}
	return ""
}

// stripPossessiveName trims common Armenian/EN possessive endings to get the base label.
func stripPossessiveName(word string) string {
	w := strings.TrimSpace(word)
	if w == "" {
		return ""
	}
	suffixes := []string{
		"ից", "յից", "նից", "ենից", "էնց", "ենց", "իցը",
		"enc", "ents", "enz", "yic", "ic",
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(w, suf) && len(w) > len(suf)+1 {
			w = strings.TrimSuffix(w, suf)
			break
		}
	}
	w = strings.Trim(w, "'’\"`.,;:!?- ")
	if len(w) < 2 {
		return ""
	}
	return w
}

func canonicalKinshipLabel(word string) string {
	if word == "" {
		return ""
	}
	key := normalizeText(word)
	if key == "" {
		return ""
	}
	if val, ok := kinshipLabels[key]; ok {
		return val
	}
	return ""
}

func possessiveLabel(label string) string {
	lbl := strings.TrimSpace(label)
	if lbl == "" {
		return label
	}
	lbl = capitalizeFirst(lbl)
	if strings.HasSuffix(lbl, "ի") || strings.HasSuffix(lbl, "i") || strings.HasSuffix(lbl, "-ի") {
		return lbl
	}
	return lbl + "ի"
}

func capitalizeFirst(input string) string {
	if input == "" {
		return input
	}
	runes := []rune(input)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func isNonNameLabel(label string) bool {
	text := normalizeText(label)
	if text == "" {
		return true
	}
	words := strings.Fields(text)
	for _, word := range words {
		if _, blocked := nonNameTokens[word]; blocked {
			return true
		}
		if strings.Contains(word, "կանչ") || strings.Contains(word, "գն") || strings.Contains(word, "երթ") {
			return true
		}
		if strings.Contains(word, "kanch") || strings.Contains(word, "gn") || strings.Contains(word, "ert") {
			return true
		}
	}
	return false
}

func isNonHomeHousePhrase(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	if !strings.Contains(text, "տուն") && !strings.Contains(text, "house") && !strings.Contains(text, "дом") {
		return false
	}
	nonHomeTokens := []string{
		"օպերա", "opera",
		"թատրոն", "theatre", "theater", "театр",
		"թանգարան", "museum", "музей",
		"տուն-թանգարան", "дом-музей", "house-museum", "house museum",
	}
	for _, token := range nonHomeTokens {
		if strings.Contains(text, token) {
			return true
		}
	}
	return false
}

func detectHomeIntent(transcript string) string {
	text := normalizeText(transcript)
	if text == "" {
		return ""
	}
	if isNonHomeHousePhrase(text) {
		return ""
	}
	if strings.Contains(text, "տունից") || strings.Contains(text, "տնից") || strings.Contains(text, "տանից") || strings.Contains(text, "tnic") || strings.Contains(text, "tanic") {
		return "from"
	}
	if strings.Contains(text, "տուն") || strings.Contains(text, "տունը") || strings.Contains(text, "տան") || strings.Contains(text, "tun") {
		return "to"
	}
	return ""
}

func isAmbiguousHome(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	if !strings.Contains(text, "տուն") && !strings.Contains(text, "tun") {
		return false
	}
	return false
}

// detectSavedAddressIntent detects references to saved address types (home, work, gym) and guesses direction (to/from).
func detectSavedAddressIntent(transcript string) (addrType, role string) {
	text := normalizeText(transcript)
	if text == "" {
		return "", ""
	}
	// If the phrase contains a custom label before "home" (e.g., "հորքուրենց տուն"), let the custom-label flow handle it.
	if detectCustomHomeLabel(transcript, nil) != "" {
		return "", ""
	}
	homeWords := []string{"տուն", "տունը", "տան", "tun", "home", "dom", "дом", "домой", "домаш", "doma", "domoy", "domash"}
	workWords := []string{"աշխատանք", "գործ", "գործի", "գրասենյակ", "աշխատավայր", "office", "work", "job", "ashkatanq", "работ", "офис", "rabot", "rabota", "ofis"}
	gymWords := []string{"մարզասրահ", "ֆիթնես", "ֆիտնես", "gym", "fitness", "ֆիթնեսը", "sportzal", "marzasrah", "спортзал", "тренаж", "trenazh"}
	tokens := strings.Fields(text)
	typeCandidates := []struct {
		typ   string
		words []string
	}{
		{typ: "home", words: homeWords},
		{typ: "work", words: workWords},
		{typ: "gym", words: gymWords},
	}
	addrType, addrIndex := findSavedAddressToken(tokens, typeCandidates)
	if addrType == "" {
		return "", ""
	}
	if addrType == "home" && isNonHomeHousePhrase(text) {
		return "", ""
	}
	role = roleFromTokenContext(tokens, addrIndex)
	if role == "" {
		role = "to"
		if explicitFromIntent(transcript) {
			role = "from"
		}
	}
	return addrType, role
}

func findSavedAddressToken(tokens []string, candidates []struct {
	typ   string
	words []string
}) (string, int) {
	for i, tok := range tokens {
		for _, candidate := range candidates {
			if tokenMatchesAny(tok, candidate.words) {
				return candidate.typ, i
			}
		}
	}
	return "", -1
}

func tokenMatchesAny(token string, words []string) bool {
	for _, word := range words {
		if token == word || strings.Contains(token, word) {
			return true
		}
	}
	return false
}

func roleFromTokenContext(tokens []string, addrIndex int) string {
	if addrIndex <= 0 || addrIndex >= len(tokens) {
		return ""
	}
	for i := addrIndex - 1; i >= 0; i-- {
		if isFromMarker(tokens[i]) {
			return "from"
		}
		if isToMarker(tokens[i]) {
			return "to"
		}
	}
	return ""
}

func detectAddressChangeIntent(transcript string) string {
	text := normalizeText(transcript)
	if text == "" {
		return ""
	}
	changeWords := []string{
		"change", "update", "edit", "replace", "modify", "set new", "new address",
		"փոխել", "փոխիր", "փոխեք", "փոխեմ", "փոխենք", "փոխարինել", "թարմացնել", "թարմացրու", "թարմացրեք", "նորացնել",
		"izmenit", "pomenyat", "obnovit", "zamenit", "smenit", "redaktirovat",
		"изменить", "измените", "поменять", "поменяйте", "обновить", "обновите", "заменить", "сменить", "редактировать",
	}
	hasChange := false
	for _, word := range changeWords {
		if strings.Contains(text, normalizeText(word)) {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return ""
	}
	addrType, _ := detectSavedAddressIntent(transcript)
	return addrType
}

func explicitFromIntent(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	if strings.Contains(text, "տունից") || strings.Contains(text, "տնից") || strings.Contains(text, "տանից") || strings.Contains(text, "tnic") || strings.Contains(text, "tanic") {
		return true
	}
	if strings.Contains(text, "որտեղից") || strings.Contains(text, "from") {
		return true
	}
	if strings.Contains(text, "ից") {
		return true
	}
	return false
}

func explicitToIntent(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	toWords := []string{"դեպի", "ուր", "ուր ենք գնում", "գնալ", "աշխատանք", "մարզասրահ", "to", "կրկես", "circus"}
	for _, word := range toWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func explicitToIntentCustom(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	toWords := []string{"դեպի", "ուր", "ուր ենք գնում", "գնալ", "երթանք", "երթալ", "gnalu", "gnal", "ertank", "ertal", "depi", "to", "կրկես", "circus"}
	for _, word := range toWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func isConfirmIntent(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	confirmWords := []string{
		"այո", "հայո", "հա", "հա՛", "հաո",
		"ayo", "hayo", "ha yo", "ayoo", "haio",
		"ok", "okay", "օք", "լավ", "yes", "yeah", "yep",
		"да", "ага",
		"կանչիր", "կանչեք", "կարող ես", "կարող եք",
	}
	tokens := strings.Fields(text)
	if len(tokens) == 0 {
		return false
	}
	tokenSet := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		tokenSet[tok] = struct{}{}
	}
	for _, word := range confirmWords {
		w := normalizeText(word)
		if w == "" {
			continue
		}
		if strings.Contains(w, " ") {
			if strings.Contains(text, w) {
				return true
			}
			continue
		}
		if _, ok := tokenSet[w]; ok {
			return true
		}
	}
	return false
}

func isDeclineIntent(transcript string) bool {
	text := strings.ToLower(strings.TrimSpace(transcript))
	if text == "" {
		return false
	}
	declineWords := []string{
		"ոչ", "չէ", "չէ՛", "չէէ", "ոչէ", "ոչ,",
		"no", "nope", "нет",
		"հարկ չկա", "պետք չէ",
	}
	for _, word := range declineWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func isCancelIntent(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	phrases := []string{
		"cancel", "cancle", "cancel it", "cancel order", "cancel the order", "cancel ride", "cancel my ride",
		"cancel trip", "cancel request", "abort", "abort request", "stop", "stop it", "stop the ride",
		"nevermind", "never mind", "forget it", "drop it",
		"отмена", "отмени", "отменить", "отменяй", "отмените", "отмени заказ", "отменить заказ",
		"отмена заказа", "отмените заказ", "останови", "остановите", "прекрати", "прекратите",
		"չեղարկել", "չեղարկիր", "չեղարկեք", "չեղարկի", "չեղարկում", "չեղարկել պատվերը",
		"դադարեցրու", "դադարեցրեք", "կանգ առ", "կանգնիր", "կանգնեք", "բեկանել",
		"chexarkel", "chexarkir", "chexarkeq", "chexarki", "dadar", "kang ar", "bekanel",
	}
	for _, phrase := range phrases {
		if strings.Contains(text, normalizeText(phrase)) {
			return true
		}
	}
	return false
}

func cancelMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Хорошо, отменил."
	case "en":
		return "Okay, cancelled."
	default:
		return "Լավ, չեղարկեցի։"
	}
}

func okMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Хорошо."
	case "en":
		return "Okay."
	default:
		return "Լավ։"
	}
}

func profanityMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, говорите вежливо. Вызвать такси?"
	case "en":
		return "Please be polite. Call a taxi?"
	default:
		return "Խնդրում եմ քաղաքավարի խոսեք։ Տաքսի կանչե՞մ։"
	}
}

func unclearInputMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, уточните. Вызвать такси?"
	case "en":
		return "Please clarify. Call a taxi?"
	default:
		return "Խնդրում եմ հստակեցրեք։ Տաքսի կանչե՞մ։"
	}
}

func askPickupMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, укажите, откуда вас забрать."
	case "en":
		return "Please tell me where to pick you up."
	default:
		return "Խնդրում եմ ասեք որտեղից վերցնենք։"
	}
}

func askDestinationMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, укажите, куда едем."
	case "en":
		return "Please tell me where we're going."
	default:
		return "Խնդրում եմ ասեք ուր ենք գնում։"
	}
}

func askAddressLabelMessage(lang, label string) string {
	clean := strings.TrimSpace(label)
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		if clean == "" {
			return "Пожалуйста, укажите адрес."
		}
		return fmt.Sprintf("Пожалуйста, укажите адрес %s.", clean)
	case "en":
		if clean == "" {
			return "Please provide the address."
		}
		return fmt.Sprintf("Please provide the %s address.", clean)
	default:
		if clean == "" {
			return "Խնդրում եմ ասեք հասցեն։"
		}
		return fmt.Sprintf("Խնդրում եմ ասեք %s հասցեն։", possessiveLabel(clean))
	}
}

func clarifyHomeRoleMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Дом — это место подачи или пункт назначения?"
	case "en":
		return "Is home the pickup point or the destination?"
	default:
		return "Տունը ելակետն է՞, թե՞ գնալու հասցեն։"
	}
}

func clarifyIntentMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, четко скажите, что вы хотите."
	case "en":
		return "Please clearly say what you want."
	default:
		return "Խնդրում եմ հստակ ասեք ինչ եք ուզում։"
	}
}

func repeatMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, повторите."
	case "en":
		return "Please repeat."
	default:
		return "Խնդրում եմ կրկնեք։"
	}
}

func taxiOnTheWayMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Такси уже едет."
	case "en":
		return "The taxi is on the way."
	default:
		return "Տաքսին ճանապարհին է։"
	}
}

func sameAddressMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Похоже, это один и тот же адрес. Пожалуйста, укажите, куда едем."
	case "en":
		return "Looks like it's the same address. Please tell me where we're going."
	default:
		return "Կարծես նույն հասցեն ստացվեց։ Խնդրում եմ ասեք ուր ենք գնում։"
	}
}

func clarifyAddressMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, уточните адрес."
	case "en":
		return "Please clarify the address."
	default:
		return "Խնդրում եմ հստակեցրեք հասցեն։"
	}
}

func chooseCandidateMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, выберите вариант и скажите номер."
	case "en":
		return "Please choose one and say the number."
	default:
		return "Խնդրում եմ ընտրեք մեկը և ասեք համարն։"
	}
}

func mustChooseCandidateMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, выберите вариант сами и скажите номер."
	case "en":
		return "Please choose an option yourself and say the number."
	default:
		return "Խնդրում եմ ինքներդ ընտրեք տարբերակը և ասեք համարն։"
	}
}

func specifyPickupAddressMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Пожалуйста, уточните адрес подачи."
	case "en":
		return "Please clarify the pickup address."
	default:
		return "Խնդրում եմ հստակեցրեք վերցնելու հասցեն։"
	}
}

func locationLookupFailedMessage(lang, direction string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		if direction == "from" {
			return "Не нашел адрес подачи на карте. Пожалуйста, уточните."
		}
		return "Не нашел адрес назначения на карте. Пожалуйста, уточните."
	case "en":
		if direction == "from" {
			return "I couldn't find the pickup address on the map. Please be more specific."
		}
		return "I couldn't find the destination address on the map. Please be more specific."
	default:
		if direction == "from" {
			return "Չգտա ելակետը քարտեզում։ Խնդրում եմ գրեք ավելի հստակ։"
		}
		return "Չգտա գնալու հասցեն քարտեզում։ Խնդրում եմ գրեք ավելի հստակ։"
	}
}

func addressNotFoundNearbyMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Не нашел адрес на карте. Пожалуйста, уточните или укажите ближайший ориентир."
	case "en":
		return "I couldn't find the address on the map. Please be more specific or provide a nearby landmark."
	default:
		return "Չգտա հասցեն քարտեզում։ Խնդրում եմ գրեք ավելի հստակ կամ մոտակա նշանավոր տեղ։"
	}
}

func mapsUnavailableMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Картографический сервис недоступен. Пожалуйста, укажите адрес."
	case "en":
		return "The map service is unavailable. Please tell me the address."
	default:
		return "Քարտեզային ծառայությունը անհասանելի է։ Խնդրում եմ ասեք հասցեն։"
	}
}

func confirmTaxiOrderMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Подтвердить заказ такси?"
	case "en":
		return "Confirm the taxi order?"
	default:
		return "Հաստատե՞լ տաքսու պատվերը։"
	}
}

func confirmTaxiMessage(lang, fromAddr, toAddr string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return fmt.Sprintf("Подтвердить такси %s → %s?", fromAddr, toAddr)
	case "en":
		return fmt.Sprintf("Confirm the taxi %s → %s?", fromAddr, toAddr)
	default:
		return fmt.Sprintf("Հաստատե՞լ տաքսին %s → %s։", fromAddr, toAddr)
	}
}

func pendingTaxiDecisionMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Ваш запрос такси еще в процессе. Сначала подтвердите или отмените, потом отвечу на ваш вопрос."
	case "en":
		return "Your taxi request is still in progress. Please confirm or cancel it first, then I can answer your question."
	default:
		return "Տաքսի կանչը դեռ ընթացքի մեջ է։ Խնդրում եմ հաստատեք կամ չեղարկեք, հետո կպատասխանեմ ձեր հարցին։"
	}
}

func outsideServiceMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Мы работаем только в Ереване. Адрес в Ереване не найден. Выберите на карте или укажите точнее."
	case "en":
		return "We only serve Yerevan. I couldn't find a Yerevan address. Please select on the map or be more specific."
	default:
		return "Մենք աշխատում ենք միայն Երևանում։ Երևանում հասցե չգտա։ Խնդրում եմ ընտրեք քարտեզից կամ գրեք ավելի հստակ։"
	}
}

func outsideLocationMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Мы работаем только в Ереване. Ваше местоположение вне Еревана."
	case "en":
		return "We only serve Yerevan. Your location is outside Yerevan."
	default:
		return "Մենք աշխատում ենք միայն Երևանում։ Ձեր գտնվելու վայրը Երևանից դուրս է։"
	}
}

func greetingMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Здравствуйте."
	case "en":
		return "Hello."
	default:
		return "Բարև։"
	}
}

func wellbeingMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Спасибо, я такси ассистент. Вызвать такси?"
	case "en":
		return "Thanks, I am a taxi assistant. Call a taxi?"
	default:
		return "Շնորհակալ եմ, ես տաքսի օգնական եմ։ Տաքսի կանչե՞մ։"
	}
}

func offerTaxiQuestion(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Я такси ассистент. Вызвать такси?"
	case "en":
		return "I am a taxi assistant. Call a taxi?"
	default:
		return "Ես տաքսի օգնական եմ։ Տաքսի կանչե՞մ։"
	}
}

func locationUnavailableMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Не вижу ваше местоположение. Пожалуйста, выберите на карте."
	case "en":
		return "I can't see your location. Please select it on the map."
	default:
		return "Չեմ տեսնում ձեր տեղադրությունը։ Խնդրում եմ ընտրեք քարտեզից։"
	}
}

func locationNotFoundMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Не нашел это место. Выберите на карте или укажите точнее."
	case "en":
		return "I couldn't find that place. Please select it on the map or be more specific."
	default:
		return "Չգտա այդ տեղը։ Խնդրում եմ ընտրեք քարտեզից կամ գրեք ավելի հստակ։"
	}
}

func isQuestionLike(transcript string) bool {
	if strings.Contains(transcript, "?") || strings.Contains(transcript, "՞") {
		return true
	}
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	questionWords := []string{"ինչ", "ինչու", "որտեղ", "ուր", "երբ", "ով", "ինչպես", "քանի", "որքան"}
	for _, word := range questionWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func hasLetters(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func detectResponseLanguage(transcript string, pending *llm.PendingState) string {
	if hasLetters(transcript) {
		return lang.Detect(transcript)
	}
	if pending != nil && strings.TrimSpace(pending.Question) != "" {
		return lang.Detect(pending.Question)
	}
	return lang.Detect(transcript)
}

func shouldInterruptTaxiFlow(pending *llm.PendingState, transcript string) bool {
	if pending == nil || pending.Action != "call_taxi" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(pending.Step), "await_taxi_decision") {
		return false
	}
	if isConfirmIntent(transcript) || isDeclineIntent(transcript) || isCancelIntent(transcript) {
		return false
	}
	if detectAddressChangeIntent(transcript) != "" {
		return true
	}
	return isQuestionLike(transcript)
}

func isWhereAmIQuestion(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	phrases := []string{
		"where am i", "where i am", "where am i now", "where are we", "where are we now",
		"where is my location", "what is my location", "whats my location", "current location",
		"where am i located", "my position", "what is my position", "my coordinates",
		"где я", "где я сейчас", "где я нахожусь", "где нахожусь", "где мы", "где мы находимся",
		"мое местоположение", "моё местоположение", "моя локация", "где моя локация", "текущее местоположение",
		"որտեղ եմ", "որտեղ եմ հիմա", "որտեղ եմ գտնվում", "որտեղ եմ հիմա գտնվում",
		"որտեղ ենք", "որտեղ ենք հիմա", "իմ գտնվելու վայրը", "իմ տեղը", "իմ դիրքը", "իմ լոկացիան",
		"vortegh em", "vortegh em hima", "vortegh em gtnvum", "im texy vortex e",
	}
	for _, phrase := range phrases {
		if strings.Contains(text, normalizeText(phrase)) {
			return true
		}
	}
	return false
}

func whereAmIMessage(lang string, hasLocation bool, addr string, lat, lng float64) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		if !hasLocation {
			return "Я не вижу ваше местоположение."
		}
		return fmt.Sprintf("Вы сейчас находитесь здесь: %s.", formatLocation(addr, lat, lng))
	case "en":
		if !hasLocation {
			return "I can't see your location."
		}
		return fmt.Sprintf("You're here: %s.", formatLocation(addr, lat, lng))
	default:
		if !hasLocation {
			return "Չեմ տեսնում ձեր դիրքը։"
		}
		return fmt.Sprintf("Դուք հիմա այստեղ եք՝ %s։", formatLocation(addr, lat, lng))
	}
}

func formatLocation(addr string, lat, lng float64) string {
	clean := strings.TrimSpace(addr)
	if clean != "" {
		return clean
	}
	if lat != 0 || lng != 0 {
		return fmt.Sprintf("%f,%f", lat, lng)
	}
	return ""
}

const yerevanFallbackRadiusMeters = 25000.0

func (h *Handler) isLocationAllowed(address string, lat, lng float64) bool {
	if strings.TrimSpace(address) != "" && containsYerevan(address) {
		return true
	}
	if lat == 0 && lng == 0 {
		return true
	}
	centerLat := h.cfg.GoogleMapsDefaultLat
	centerLng := h.cfg.GoogleMapsDefaultLng
	if centerLat == 0 && centerLng == 0 {
		return false
	}
	return distanceMeters(lat, lng, centerLat, centerLng) <= yerevanFallbackRadiusMeters
}

func distanceMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadius = 6371000.0
	toRadians := func(deg float64) float64 {
		return deg * math.Pi / 180
	}
	lat1Rad := toRadians(lat1)
	lat2Rad := toRadians(lat2)
	dLat := toRadians(lat2 - lat1)
	dLng := toRadians(lng2 - lng1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1Rad)*math.Cos(lat2Rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return earthRadius * c
}

func isProfanity(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	words := []string{
		"fuck", "dick", "suck", "pussy", "shit", "bitch", "asshole", "cunt", "whore", "slut", "fag", "faggot",
		"douche", "douchebag", "cock", "twat", "bastard", "jerkoff", "nigger", "nigga",
		"dalbayob", "dolbayob", "dolboyob", "dolbaeb", "dalbaeb",
		"ебать", "ебал", "ебу", "ебёт", "ебат", "ебан", "ебаный", "ебанный", "ёб",
		"ebat", "ebal", "ebu", "ebet", "eban", "ebany", "ebann", "yebat", "yebal", "yebu", "yebet", "yeban", "yobany", "yobann",
		"пизда", "пиздец", "пизд", "pizda", "pizdec", "pizd",
		"долбоёб", "долбоеб", "долбаёб", "долбаеб",
		"сука", "сучка", "suka", "suchka",
		"блядь", "блять", "blyad", "blyat",
		"хуй", "хуи", "хуйня", "хуев", "хуёв", "huy", "hui", "khuy", "xuy",
		"пидор", "пидарас", "пидараз", "pidor", "pidaras", "pidoras",
		"мудак", "mudak",
		"говно", "govno",
		"жопа", "жоп", "zhopa", "zhop",
		"гандон", "gandon",
		"шлюха", "шлюх", "shluha", "shluh",
		"залупа", "zalupa",
		"ублюдок", "ublyudok",
		"klir", "կլիր", "կլր", "կլրիս", "կլիրիս", "կլիրիսվրից", "կլրիսվրից", "klris", "klrisvric",
		"puc", "puci", "պուց", "պուցի", "pucvric", "պուցվրից",
		"qunel", "qnel", "qanal", "qunas", "qurnas", "qunem", "qnum", "քունեմ",
		"boz", "bozic", "բոզ", "բոզից", "բոզիկ", "բոզի",
		"poop", "shit", "քաք", "kak", "kaki",
	}
	noSpace := strings.ReplaceAll(text, " ", "")
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
		if strings.Contains(noSpace, word) {
			return true
		}
	}
	return false
}

func isGreetingOnly(transcript string) bool {
	found, remainder := stripGreetingPhrase(transcript)
	return found && strings.TrimSpace(remainder) == ""
}

func isWellbeingQuestion(transcript string) bool {
	normalized := normalizeText(transcript)
	if normalized == "" {
		return false
	}
	if found, remainder := stripGreetingPhrase(transcript); found && strings.TrimSpace(remainder) != "" {
		normalized = remainder
	}
	normalized = strings.ReplaceAll(normalized, "'", "")
	normalized = strings.ReplaceAll(normalized, "’", "")
	phrases := []string{
		"how are you", "how are u", "how r u", "hows it going", "how is it going", "how are things", "whats up", "what is up",
		"как дела", "как ты", "как вы", "как поживаешь", "как поживаете", "как жизнь", "как сам", "что нового", "что новенького",
		"ինչ կա", "ինչ կաս", "ինչ կա նոր", "ինչ նորություն", "ինչպես ես", "գործերդ ոնց են", "գործերդ ինչպես են", "գործերն ինչպես են",
		"inch ka", "inch kas", "inch ka nor", "inch es", "vonts es", "vonc es", "vonts en", "vonc en",
		"gorterd vonc en", "gorcerd vonc en", "gorcerd inchpes en", "gorterd inchpes en",
	}
	for _, phrase := range phrases {
		if strings.Contains(normalized, phrase) {
			return true
		}
	}
	return false
}

func stripGreetingPhrase(text string) (bool, string) {
	normalized := normalizeText(text)
	if normalized == "" {
		return false, ""
	}
	found := false
	phrases := []string{
		"good morning", "good afternoon", "good evening",
		"доброе утро", "добрый день", "добрый вечер",
		"բարև ձեզ", "բարեւ ձեզ",
		"barev dzez", "privet", "zdravstvuite",
	}
	for _, phrase := range phrases {
		if strings.Contains(normalized, phrase) {
			normalized = strings.ReplaceAll(normalized, phrase, " ")
			found = true
		}
	}
	words := map[string]struct{}{
		"բարև":         {},
		"բարեւ":        {},
		"ողջույն":      {},
		"hello":        {},
		"hi":           {},
		"hey":          {},
		"hola":         {},
		"bonjour":      {},
		"salut":        {},
		"ciao":         {},
		"привет":       {},
		"здравствуйте": {},
		"privet":       {},
		"hallo":        {},
	}
	tokens := strings.Fields(normalized)
	filtered := tokens[:0]
	for _, tok := range tokens {
		if _, ok := words[tok]; ok {
			found = true
			continue
		}
		filtered = append(filtered, tok)
	}
	return found, strings.Join(filtered, " ")
}

func isUnclearInput(transcript string) bool {
	text := strings.TrimSpace(transcript)
	if text == "" {
		return true
	}
	armenianCount := 0
	letterCount := 0
	for _, r := range text {
		if unicode.In(r, unicode.Armenian) {
			armenianCount++
			letterCount++
			continue
		}
		if unicode.IsLetter(r) {
			letterCount++
		}
	}
	if armenianCount == 0 && !strings.ContainsAny(text, "0123456789") && letterCount > 0 {
		return true
	}
	return false
}

func inferMissingFields(question string) []string {
	text := normalizeText(question)
	if text == "" {
		return nil
	}
	if strings.Contains(text, "որտեղից") {
		return []string{"from_address"}
	}
	if strings.Contains(text, "ուր ենք գնում") || strings.Contains(text, "ուր") {
		return []string{"to_address"}
	}
	if strings.Contains(text, "հասցեն") {
		return []string{"address"}
	}
	return nil
}

func detectPlaceIntent(transcript string) string {
	text := normalizeText(transcript)
	if text == "" {
		return ""
	}
	intentMap := map[string][]string{
		"pharmacy":        {"դեղատուն", "դեղատներ", "pharmacy", "deghatun", "deghatun", "degatun", "drugstore"},
		"hospital":        {"հիվանդանոց", "hospital", "hivandanoc", "hivand", "medical"},
		"gas station":     {"բենզալցակայան", "գազալցակայան", "gas station", "fuel", "benz", "benzin", "gaz"},
		"supermarket":     {"սուպերմարկետ", "խանութ", "supermarket", "market", "super", "supermarket", "kayaran"},
		"bank":            {"բանկ", "bank"},
		"school":          {"դպրոց", "school", "dproc"},
		"airport":         {"օդանավակայան", "airport", "odnavakayan", "odhanavakayan"},
		"cafe":            {"սրճարան", "սրճարաններ", "սրտյարան", "սրտարան", "սրդարան", "կաֆե", "cafe", "coffee", "srjaran", "srcharan", "surcharan", "kafe"},
		"restaurant":      {"ռեստորան", "restaurant", "սննդարան", "restoran", "restoran"},
		"bar":             {"բար", "bar", "pub"},
		"cascade complex": {"կասկադ", "կասկադը", "kaskad", "kaskady", "cascade", "yerevan cascade"},
		"circus":          {"կրկես", "circus"},
	}
	for place, keywords := range intentMap {
		for _, keyword := range keywords {
			if strings.Contains(text, keyword) {
				return place
			}
		}
	}
	return ""
}

func placeCategory(placeType string) string {
	switch placeType {
	case "pharmacy":
		return "pharmacy"
	case "hospital":
		return "hospital"
	case "gas station":
		return "gas_station"
	case "supermarket":
		return "supermarket"
	case "bank":
		return "bank"
	case "school":
		return "school"
	case "airport":
		return "airport"
	case "cafe":
		return "cafe,coffee_shop"
	case "restaurant":
		return "restaurant"
	case "bar":
		return "bar"
	case "cascade complex":
		return "tourist_attraction"
	case "circus":
		return "amusement_park"
	default:
		return ""
	}
}

func normalizeText(input string) string {
	text := strings.ToLower(strings.TrimSpace(input))
	replacer := strings.NewReplacer(
		"՞", "",
		"?", "",
		"։", "",
		",", "",
		":", "",
		";", "",
		"!", "",
	)
	text = replacer.Replace(text)
	text = strings.Join(strings.Fields(text), " ")
	return text
}

func addressesEqual(a, b string) bool {
	return normalizeText(a) == normalizeText(b)
}

func containsArmenian(text string) bool {
	for _, r := range text {
		if unicode.In(r, unicode.Armenian) {
			return true
		}
	}
	return false
}

func containsLatin(text string) bool {
	for _, r := range text {
		if unicode.In(r, unicode.Latin) {
			return true
		}
	}
	return false
}

func containsCyrillic(text string) bool {
	for _, r := range text {
		if unicode.In(r, unicode.Cyrillic) {
			return true
		}
	}
	return false
}

func containsYerevan(text string) bool {
	normalized := normalizeText(text)
	if normalized == "" {
		return false
	}
	markers := []string{
		"yerevan", "erevan", "erivan", "yerewan", "erewan",
		"ереван",
		"երևան", "երեվան", "երեւան",
	}
	for _, marker := range markers {
		if strings.Contains(normalized, normalizeText(marker)) {
			return true
		}
	}
	return false
}

func filterPlacesToYerevan(places []maps.Place) []maps.Place {
	if len(places) == 0 {
		return nil
	}
	filtered := make([]maps.Place, 0, len(places))
	for _, place := range places {
		if containsYerevan(place.Address) || containsYerevan(place.Name) {
			filtered = append(filtered, place)
		}
	}
	return filtered
}

func isStopLocationToken(token string) bool {
	_, ok := locationStopTokens[token]
	return ok
}

func hasLetter(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func looksLikePlusCode(text string) bool {
	clean := strings.ToUpper(strings.TrimSpace(text))
	if !strings.Contains(clean, "+") {
		return false
	}
	parts := strings.Split(clean, "+")
	if len(parts) != 2 || len(parts[0]) < 4 || len(parts[1]) < 2 {
		return false
	}
	for _, part := range parts {
		for _, r := range part {
			if !(r >= 'A' && r <= 'Z') && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func looksLikeCoordinateInput(text string) bool {
	parts := strings.Split(strings.TrimSpace(text), ",")
	if len(parts) != 2 {
		return false
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lng, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil {
		return false
	}
	if math.Abs(lat) > 90 || math.Abs(lng) > 180 {
		return false
	}
	return true
}

func splitQueryTokens(text string) []string {
	normalized := normalizeText(text)
	if normalized == "" {
		return nil
	}
	rawTokens := strings.Fields(normalized)
	tokens := make([]string, 0, len(rawTokens))
	for _, raw := range rawTokens {
		if looksLikePlusCode(raw) {
			tokens = append(tokens, raw)
			continue
		}
		parts := strings.FieldsFunc(raw, func(r rune) bool {
			switch r {
			case '/', '-', '_':
				return true
			}
			return false
		})
		for _, part := range parts {
			part = strings.TrimFunc(part, func(r rune) bool {
				return !unicode.IsLetter(r) && !unicode.IsDigit(r)
			})
			if part == "" {
				continue
			}
			tokens = append(tokens, part)
		}
	}
	return tokens
}

func queryMatchTokens(inputs []string) ([]string, bool) {
	tokenSet := make(map[string]struct{})
	hasWord := false
	addTokens := func(text string) {
		for _, tok := range splitQueryTokens(text) {
			tok = normalizeText(tok)
			if tok == "" || isStopLocationToken(tok) {
				continue
			}
			if !hasDigits(tok) && len([]rune(tok)) < 3 {
				continue
			}
			if !hasLetter(tok) {
				continue
			}
			tokenSet[tok] = struct{}{}
			if strings.HasSuffix(tok, "i") && len(tok) > 3 {
				tokenSet[strings.TrimSuffix(tok, "i")] = struct{}{}
			}
			if hasLetter(tok) {
				hasWord = true
			}
		}
	}
	for _, input := range inputs {
		addTokens(input)
		if containsArmenian(input) {
			translit := transliterateArmenian(input)
			addTokens(translit)
			if stripped := stripGenitiveI(input, translit); stripped != "" && stripped != translit {
				addTokens(stripped)
			}
		}
	}
	tokens := make([]string, 0, len(tokenSet))
	for tok := range tokenSet {
		tokens = append(tokens, tok)
	}
	return tokens, hasWord
}

func filterPlacesByQuery(inputs []string, places []maps.Place) []maps.Place {
	tokens, hasWord := queryMatchTokens(inputs)
	if len(tokens) == 0 || !hasWord {
		return nil
	}
	filtered := make([]maps.Place, 0, len(places))
	for _, place := range places {
		haystack := normalizeText(strings.TrimSpace(place.Name + " " + place.Address))
		for _, token := range tokens {
			if token == "" {
				continue
			}
			if strings.Contains(haystack, token) {
				filtered = append(filtered, place)
				break
			}
		}
	}
	return filtered
}

func landmarkQueries(input string) []string {
	text := normalizeText(input)
	if text == "" {
		return nil
	}
	landmarks := map[string][]string{
		"տերյան կորյուն": {
			"Teryan St & Koryun St, Yerevan, Armenia",
			"Teryan Street and Koryun Street intersection, Yerevan, Armenia",
		},
		"teryan koryun": {
			"Teryan St & Koryun St, Yerevan, Armenia",
			"Teryan Street and Koryun Street intersection, Yerevan, Armenia",
		},
		"teryan/koryun": {
			"Teryan St & Koryun St, Yerevan, Armenia",
			"Teryan Street and Koryun Street intersection, Yerevan, Armenia",
		},
		"առաջին մաս": {
			"1st microdistrict, Yerevan, Armenia",
			"1st district, Yerevan, Armenia",
			"Nor Nork 1st District, Yerevan, Armenia",
			"1st masiv, Yerevan, Armenia",
		},
		"երկրորդ մաս": {
			"2nd microdistrict, Yerevan, Armenia",
			"2nd district, Yerevan, Armenia",
			"Nor Nork 2nd District, Yerevan, Armenia",
			"2nd masiv, Yerevan, Armenia",
		},
		"երրորդ մաս": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd district, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
		},
		"երրորդ մասիվ": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
		},
		"3րդ մաս": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
		},
		"3րդ մասիվ": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
		},
		"չորրորդ մաս": {
			"4th microdistrict, Yerevan, Armenia",
			"4th district, Yerevan, Armenia",
			"Nor Nork 4th District, Yerevan, Armenia",
			"4th masiv, Yerevan, Armenia",
		},
		"հինգերորդ մաս": {
			"5th microdistrict, Yerevan, Armenia",
			"5th district, Yerevan, Armenia",
			"Nor Nork 5th District, Yerevan, Armenia",
			"5th masiv, Yerevan, Armenia",
		},
		"վեցերորդ մաս": {
			"6th microdistrict, Yerevan, Armenia",
			"6th district, Yerevan, Armenia",
			"Nor Nork 6th District, Yerevan, Armenia",
			"6th masiv, Yerevan, Armenia",
		},
		"յոթերորդ մաս": {
			"7th microdistrict, Yerevan, Armenia",
			"7th district, Yerevan, Armenia",
			"Nor Nork 7th District, Yerevan, Armenia",
			"7th masiv, Yerevan, Armenia",
		},
		"ութերորդ մաս": {
			"8th microdistrict, Yerevan, Armenia",
			"8th district, Yerevan, Armenia",
			"Nor Nork 8th District, Yerevan, Armenia",
			"8th masiv, Yerevan, Armenia",
		},
		"իններորդ մաս": {
			"9th microdistrict, Yerevan, Armenia",
			"9th district, Yerevan, Armenia",
			"Nor Nork 9th District, Yerevan, Armenia",
			"9th masiv, Yerevan, Armenia",
		},
		"1ին մաս": {
			"1st microdistrict, Yerevan, Armenia",
			"1st masiv, Yerevan, Armenia",
			"Nor Nork 1st District, Yerevan, Armenia",
		},
		"2րդ մաս": {
			"2nd microdistrict, Yerevan, Armenia",
			"2nd masiv, Yerevan, Armenia",
			"Nor Nork 2nd District, Yerevan, Armenia",
		},
		"3rd mas": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
		},
		"3rd masiv": {
			"3rd microdistrict, Yerevan, Armenia",
			"3rd masiv, Yerevan, Armenia",
			"Nor Nork 3rd District, Yerevan, Armenia",
		},
		"masiv": {
			"Microdistrict, Yerevan, Armenia",
		},
		"կենտրոն": {
			"Kentron District, Yerevan, Armenia",
			"Downtown Yerevan, Armenia",
			"Center, Yerevan, Armenia",
		},
		"kentron": {
			"Kentron District, Yerevan, Armenia",
			"Downtown Yerevan, Armenia",
			"Center, Yerevan, Armenia",
		},
		"աջափնյակ": {
			"Ajapnyak District, Yerevan, Armenia",
		},
		"ajapnyak": {
			"Ajapnyak District, Yerevan, Armenia",
		},
		"արաբկիր": {
			"Arabkir District, Yerevan, Armenia",
		},
		"arabkir": {
			"Arabkir District, Yerevan, Armenia",
		},
		"դավթաշեն": {
			"Davtashen District, Yerevan, Armenia",
		},
		"davtashen": {
			"Davtashen District, Yerevan, Armenia",
		},
		"շենգավիթ": {
			"Shengavit District, Yerevan, Armenia",
		},
		"shengavit": {
			"Shengavit District, Yerevan, Armenia",
		},
		"մալաթիա": {
			"Malatia-Sebastia District, Yerevan, Armenia",
		},
		"սեբաստիա": {
			"Malatia-Sebastia District, Yerevan, Armenia",
		},
		"malatia": {
			"Malatia-Sebastia District, Yerevan, Armenia",
		},
		"sebastia": {
			"Malatia-Sebastia District, Yerevan, Armenia",
		},
		"bangladesh": {
			"Bangladesh neighborhood, Yerevan, Armenia",
			"Malatia-Sebastia District, Yerevan, Armenia",
		},
		"նոր նորք": {
			"Nor Nork District, Yerevan, Armenia",
		},
		"nor nork": {
			"Nor Nork District, Yerevan, Armenia",
		},
		"ավան": {
			"Avan District, Yerevan, Armenia",
		},
		"avan": {
			"Avan District, Yerevan, Armenia",
		},
		"քանաքեռ զեյթուն": {
			"Kanaker-Zeytun District, Yerevan, Armenia",
		},
		"kanaker zeytun": {
			"Kanaker-Zeytun District, Yerevan, Armenia",
		},
		"զեյթուն": {
			"Kanaker-Zeytun District, Yerevan, Armenia",
		},
		"zeytun": {
			"Kanaker-Zeytun District, Yerevan, Armenia",
		},
		"նորք մարաշ": {
			"Nork-Marash District, Yerevan, Armenia",
		},
		"nork marash": {
			"Nork-Marash District, Yerevan, Armenia",
		},
		"էրեբունի": {
			"Erebuni District, Yerevan, Armenia",
		},
		"erebuni": {
			"Erebuni District, Yerevan, Armenia",
		},
		"նուբարաշեն": {
			"Nubarashen District, Yerevan, Armenia",
		},
		"nubarashen": {
			"Nubarashen District, Yerevan, Armenia",
		},
		"չարբախ": {
			"Charbakh, Yerevan, Armenia",
			"Shengavit District, Yerevan, Armenia",
		},
		"charbakh": {
			"Charbakh, Yerevan, Armenia",
			"Shengavit District, Yerevan, Armenia",
		},
		"կասկադ": {
			"Cascade Complex, Yerevan, Armenia",
			"Kaskad, Yerevan, Armenia",
			"Cascade, Yerevan, Armenia",
		},
		"օպերա": {
			"Armenian National Academic Theatre of Opera and Ballet, Yerevan, Armenia",
			"Opera House Yerevan, Armenia",
			"Opera, Yerevan, Armenia",
		},
		"հանրապետության հրապարակ": {
			"Republic Square, Yerevan, Armenia",
		},
		"ծիծեռնակաբերդ": {
			"Tsitsernakaberd, Yerevan, Armenia",
			"Armenian Genocide Memorial, Yerevan, Armenia",
		},
		"մատենադարան": {
			"Matenadaran, Yerevan, Armenia",
			"Mesrop Mashtots Institute of Ancient Manuscripts, Yerevan, Armenia",
		},
		"սուրբ գրիգոր լուսավորիչ": {
			"Saint Gregory the Illuminator Cathedral, Yerevan, Armenia",
			"St. Gregory the Illuminator Cathedral, Yerevan, Armenia",
		},
		"վերնիսաժ": {
			"Vernissage Market, Yerevan, Armenia",
			"Vernissage, Yerevan, Armenia",
		},
		"սուրբ Սարգիս": {
			"Saint Sarkis Cathedral, Yerevan, Armenia",
			"St. Sarkis Cathedral, Yerevan, Armenia",
		},
		"կապույտ մզկիթ": {
			"Blue Mosque, Yerevan, Armenia",
		},
		"ջրաշտարակ": {
			"Yerevan Water Tower, Yerevan, Armenia",
		},
		"ջրաշխարհ": {
			"Yerevan Water World, Yerevan, Armenia",
		},
		"կենդանաբանական այգի": {
			"Yerevan Zoo, Yerevan, Armenia",
			"Yerevan Zoological Garden, Yerevan, Armenia",
		},
		"հյուսիսային պողոտա": {
			"Northern Avenue, Yerevan, Armenia",
		},
		"մաշտոցի պողոտա": {
			"Mashtots Avenue, Yerevan, Armenia",
		},
		"սարյան փողոց": {
			"Saryan Street, Yerevan, Armenia",
			"Saryan Wine Street, Yerevan, Armenia",
		},
		"ազնավուրի հրապարակ": {
			"Charles Aznavour Square, Yerevan, Armenia",
		},
		"հաղթանակի այգի": {
			"Victory Park, Yerevan, Armenia",
		},
		"հաղթանակի զբոսայգի": {
			"Victory Park, Yerevan, Armenia",
		},
		"մայր Հայաստան": {
			"Mother Armenia Monument, Yerevan, Armenia",
		},
		"սիրահարների այգի": {
			"Lovers' Park, Yerevan, Armenia",
		},
		"երեբունի": {
			"Erebuni Fortress, Yerevan, Armenia",
			"Erebuni Museum, Yerevan, Armenia",
		},
		"փարաջանով": {
			"Sergei Parajanov Museum, Yerevan, Armenia",
		},
		"կոմիտասի թանգարան": {
			"Komitas Museum-Institute, Yerevan, Armenia",
		},
		"պատմության թանգարան": {
			"History Museum of Armenia, Yerevan, Armenia",
		},
		"ազգային պատկերասրահ": {
			"National Gallery of Armenia, Yerevan, Armenia",
		},
		"քաղաքապետարան": {
			"Yerevan City Hall, Yerevan, Armenia",
		},
		"կոնյակ": {
			"Yerevan Brandy Company, Yerevan, Armenia",
			"Ararat Museum, Yerevan, Armenia",
		},
		"սպորտհամերգային": {
			"Karen Demirchyan Sports and Concerts Complex, Yerevan, Armenia",
		},
		"երկաթուղային կայարան": {
			"Yerevan Railway Station, Yerevan, Armenia",
		},
		"սասունցի դավիթ": {
			"Yerevan Railway Station, Yerevan, Armenia",
		},
		"կիլիկիա": {
			"Kilikia Bus Station, Yerevan, Armenia",
		},
		"հրազդան մարզադաշտ": {
			"Hrazdan Stadium, Yerevan, Armenia",
		},
		"զվարթնոց": {
			"Zvartnots International Airport, Yerevan, Armenia",
		},
		"զվարթնոց օդանավակայան": {
			"Zvartnots International Airport, Yerevan, Armenia",
		},
		"դալմա": {
			"Dalma Garden Mall, Yerevan, Armenia",
		},
		"երևան մոլ": {
			"Yerevan Mall, Yerevan, Armenia",
		},
		"ռիո մոլ": {
			"RIO Mall, Yerevan, Armenia",
		},
		"մեգա մոլ": {
			"Mega Mall Armenia, Yerevan, Armenia",
		},
		"կարապի լիճ": {
			"Swan Lake, Yerevan, Armenia",
		},
		"անգլիական այգի": {
			"English Park, Yerevan, Armenia",
		},
		"օղակաձև այգի": {
			"Circular Park, Yerevan, Armenia",
		},
		"վազգեն Սարգսյանի մարզադաշտ": {
			"Vazgen Sargsyan Republican Stadium, Yerevan, Armenia",
		},
		"կենտրոնական բանկ": {
			"Central Bank of Armenia, Yerevan, Armenia",
		},
		"երևանի պետական համալսարան": {
			"Yerevan State University, Yerevan, Armenia",
		},
		"ամերիկյան համալսարան": {
			"American University of Armenia, Yerevan, Armenia",
		},
		"ռուս-հայկական համալսարան": {
			"Russian-Armenian University, Yerevan, Armenia",
		},
		"պոլիտեխնիկ": {
			"National Polytechnic University of Armenia, Yerevan, Armenia",
		},
		"պոլիտեխնիկական համալսարան": {
			"National Polytechnic University of Armenia, Yerevan, Armenia",
		},
		"բրյուսով": {
			"Brusov State University, Yerevan, Armenia",
		},
		"բժշկական համալսարան": {
			"Yerevan State Medical University, Yerevan, Armenia",
		},
		"կոնսերվատորիա": {
			"Komitas State Conservatory, Yerevan, Armenia",
		},
		"կոմիտասի կոնսերվատորիա": {
			"Komitas State Conservatory, Yerevan, Armenia",
		},
		"գիտությունների ակադեմիա": {
			"National Academy of Sciences of Armenia, Yerevan, Armenia",
		},
		"թումո": {
			"TUMO Center for Creative Technologies, Yerevan, Armenia",
		},
		"հանրապետության մետրո": {
			"Republic Square Metro Station, Yerevan, Armenia",
		},
		"բարեկամություն": {
			"Barekamutyun Metro Station, Yerevan, Armenia",
		},
		"մետրո բարեկամություն": {
			"Barekamutyun Metro Station, Yerevan, Armenia",
		},
		"բարեկամություն մետրո": {
			"Barekamutyun Metro Station, Yerevan, Armenia",
		},
		"մետրո երիտասրդական": {
			"Yeritasardakan Metro Station, Yerevan, Armenia",
		},
		"մետրո երիտասարդական": {
			"Yeritasardakan Metro Station, Yerevan, Armenia",
		},
		"երիտասարդական մետրո": {
			"Yeritasardakan Metro Station, Yerevan, Armenia",
		},
		"երիտասարդական": {
			"Yeritasardakan Metro Station, Yerevan, Armenia",
		},
		"մետրո սասունցի դավիթ": {
			"Sasuntsi Davit Metro Station, Yerevan, Armenia",
		},
		"սասունցի դավիթ մետրո": {
			"Sasuntsi Davit Metro Station, Yerevan, Armenia",
		},
		"մետրո զորավար անդրանիկ": {
			"Zoravar Andranik Metro Station, Yerevan, Armenia",
		},
		"զորավար անդրանիկ մետրո": {
			"Zoravar Andranik Metro Station, Yerevan, Armenia",
		},
		"անդրանիկ մետրո": {
			"Zoravar Andranik Metro Station, Yerevan, Armenia",
		},
		"մետրո գարեգին նժդեհ": {
			"Garegin Nzhdeh Metro Station, Yerevan, Armenia",
		},
		"գարեգին նժդեհ մետրո": {
			"Garegin Nzhdeh Metro Station, Yerevan, Armenia",
		},
		"մետրո շենգավիթ": {
			"Shengavit Metro Station, Yerevan, Armenia",
		},
		"շենգավիթ մետրո": {
			"Shengavit Metro Station, Yerevan, Armenia",
		},
		"մետրո չարբախ": {
			"Charbakh Metro Station, Yerevan, Armenia",
		},
		"չարբախ մետրո": {
			"Charbakh Metro Station, Yerevan, Armenia",
		},
		"մետրո մարշալ բաղրամյան": {
			"Marshal Baghramyan Metro Station, Yerevan, Armenia",
		},
		"մարշալ բաղրամյան մետրո": {
			"Marshal Baghramyan Metro Station, Yerevan, Armenia",
		},
		"մետրո հանրապետության հրապարակ": {
			"Republic Square Metro Station, Yerevan, Armenia",
		},
		"հանրապետության հրապարակ մետրո": {
			"Republic Square Metro Station, Yerevan, Armenia",
		},
		"ազատության հրապարակ": {
			"Freedom Square, Yerevan, Armenia",
		},
		"գաֆէսճեան": {
			"Cafesjian Center for the Arts, Yerevan, Armenia",
		},
		"երևանի պատմության թանգարան": {
			"Yerevan History Museum, Yerevan, Armenia",
		},
		"բուսաբանական այգի": {
			"Yerevan Botanical Garden, Yerevan, Armenia",
		},
		"մանկական երկաթուղի": {
			"Children's Railway, Yerevan, Armenia",
		},
		"հաղթանակի կամուրջ": {
			"Victory Bridge, Yerevan, Armenia",
		},
		"դավթաշեն կամուրջ": {
			"Davtashen Bridge, Yerevan, Armenia",
		},
		"զորավար Անդրանիկ": {
			"Zoravar Andranik Metro Station, Yerevan, Armenia",
		},
		"գարեգին նժդեհ": {
			"Garegin Nzhdeh Metro Station, Yerevan, Armenia",
		},
		"բաղրամյան պողոտա": {
			"Baghramyan Avenue, Yerevan, Armenia",
		},
		"կոմիտասի պողոտա": {
			"Komitas Avenue, Yerevan, Armenia",
		},
		"սայաթ-նովա": {
			"Sayat-Nova Avenue, Yerevan, Armenia",
		},
		"թումանյանի տուն-թանգարան": {
			"Hovhannes Tumanyan Museum, Yerevan, Armenia",
		},
		"խաչատրյանի տուն-թանգարան": {
			"Aram Khachaturian Museum, Yerevan, Armenia",
		},
	}
	for key, values := range landmarks {
		if strings.Contains(text, key) {
			return values
		}
	}
	return nil
}

func localLocationCandidates(input string) []llm.Candidate {
	text := normalizeText(input)
	if text == "" {
		return nil
	}
	ensureYerevanLocationsLoaded()
	tokens := splitQueryTokens(text)
	tokenSet := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		tokenSet[tok] = struct{}{}
	}
	seen := make(map[string]llm.Candidate)
	matchedKeys := make([]string, 0, 4)
	for key, values := range yerevanLocationTokens {
		if key == "" {
			continue
		}
		if _, ok := genericYerevanTokens[key]; ok {
			continue
		}
		if !hasDigits(key) && len([]rune(key)) < 3 {
			continue
		}
		matched := false
		if strings.Contains(key, " ") || strings.Contains(key, "/") || strings.Contains(key, "-") {
			matched = strings.Contains(text, key)
		} else {
			_, matched = tokenSet[key]
		}
		if !matched {
			continue
		}
		if len(matchedKeys) < 4 {
			matchedKeys = append(matchedKeys, key)
		}
		for _, value := range values {
			addr := strings.TrimSpace(value)
			if addr == "" {
				continue
			}
			addrKey := normalizeText(addr)
			if addrKey == "" {
				continue
			}
			if _, ok := seen[addrKey]; ok {
				continue
			}
			seen[addrKey] = llm.Candidate{
				Label:   addr,
				Address: addr,
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	results := make([]llm.Candidate, 0, len(seen))
	for _, candidate := range seen {
		results = append(results, candidate)
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].Address < results[j].Address
	})
	if isLocationVerbose() {
		sample := make([]string, 0, 3)
		for i := 0; i < len(results) && i < 3; i++ {
			sample = append(sample, results[i].Address)
		}
		log.Printf("loc: local candidates input=%q matched_keys=%v results=%d sample=%v", text, matchedKeys, len(results), sample)
	}
	return results
}

func isGenericYerevanResult(places []maps.Place, input string) bool {
	if len(places) != 1 {
		return false
	}
	address := normalizeText(places[0].Address)
	name := normalizeText(places[0].Name)
	addressTokens := strings.Fields(address)
	nameTokens := strings.Fields(name)
	if isGenericYerevanTokens(addressTokens) || (len(addressTokens) == 0 && isGenericYerevanTokens(nameTokens)) {
		return true
	}
	if name == "yerevan" && strings.Contains(address, "yerevan") {
		return true
	}
	return false
}

func isGenericYerevanTokens(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if _, ok := genericYerevanTokens[tok]; !ok {
			return false
		}
	}
	return true
}

var genericYerevanTokens = map[string]struct{}{
	"yerevan": {}, "erevan": {}, "erivan": {},
	"armenia": {}, "hayastan": {},
	"հայաստան": {}, "երևան": {}, "երեվան": {}, "երեւան": {},
	"армения": {}, "армении": {}, "ереван": {},
}

func chainSearchQueries(input string) []string {
	text := normalizeText(input)
	if text == "" {
		return nil
	}
	tokens := strings.Fields(text)
	hasToken := func(target string) bool {
		for _, tok := range tokens {
			if tok == target {
				return true
			}
		}
		return false
	}
	if hasToken("sas") || hasToken("սաս") || hasToken("сас") {
		return []string{
			"SAS Supermarket, Yerevan, Armenia",
			"SAS supermarket, Yerevan, Armenia",
			"SAS supermarket",
			"ՍԱՍ սուպերմարկետ, Երևան, Հայաստան",
		}
	}
	if strings.Contains(text, "yerevan city") || strings.Contains(text, "yerevan citi") || strings.Contains(text, "yeravan city") ||
		strings.Contains(text, "երևան սիթի") || strings.Contains(text, "երեվան սիթի") || strings.Contains(text, "ереван сити") {
		return []string{
			"Yerevan City Supermarket, Yerevan, Armenia",
			"Yerevan City supermarket, Yerevan, Armenia",
			"Yerevan City Supermarket",
		}
	}
	if hasToken("evrika") || hasToken("еврика") || hasToken("էվրիկա") {
		return []string{
			"Evrika Supermarket, Yerevan, Armenia",
			"Evrika supermarket, Yerevan, Armenia",
			"Evrika Supermarket",
		}
	}
	if strings.Contains(text, "nor zovq") || strings.Contains(text, "nor zovk") || strings.Contains(text, "նոր զովք") || strings.Contains(text, "нор зовк") {
		return []string{
			"Nor Zovq Supermarket, Yerevan, Armenia",
			"Nor Zovq supermarket, Yerevan, Armenia",
			"Nor Zovq Supermarket",
		}
	}
	if hasToken("zovq") || hasToken("zovk") || hasToken("զովք") || hasToken("զովկ") || hasToken("зовк") {
		return []string{
			"Zovq Supermarket, Yerevan, Armenia",
			"Zovq supermarket, Yerevan, Armenia",
			"Zovq Supermarket",
		}
	}
	if hasToken("carrefour") || hasToken("карфур") || hasToken("քարֆուր") {
		return []string{
			"Carrefour, Yerevan, Armenia",
			"Carrefour supermarket, Yerevan, Armenia",
			"Carrefour Supermarket",
		}
	}
	if hasToken("parma") || hasToken("պարմա") || hasToken("парма") {
		return []string{
			"Parma Supermarket, Yerevan, Armenia",
			"Parma supermarket, Yerevan, Armenia",
			"Parma Supermarket",
		}
	}
	return nil
}

func appendUnique(items []string, additions ...string) []string {
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		seen[item] = struct{}{}
	}
	for _, item := range additions {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		items = append(items, item)
	}
	return items
}

func expandTranslitQueries(original, base string) []string {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil
	}
	var queries []string
	queries = append(queries, base)
	queries = append(queries, fmt.Sprintf("%s, Yerevan, Armenia", base))
	if stripped := stripGenitiveI(original, base); stripped != "" && stripped != base {
		queries = append(queries, stripped)
		queries = append(queries, fmt.Sprintf("%s, Yerevan, Armenia", stripped))
		base = stripped
	}
	if !containsStreetToken(base) {
		queries = append(queries, base+" street")
		queries = append(queries, base+" st")
		queries = append(queries, fmt.Sprintf("%s street, Yerevan, Armenia", base))
	}
	return queries
}

func stripGenitiveI(original, translit string) string {
	origWords := strings.Fields(original)
	translitWords := strings.Fields(translit)
	if len(origWords) == 0 || len(translitWords) == 0 {
		return translit
	}
	limit := len(origWords)
	if len(translitWords) < limit {
		limit = len(translitWords)
	}
	for i := 0; i < limit; i++ {
		if strings.HasSuffix(origWords[i], "ի") && strings.HasSuffix(translitWords[i], "i") && len(translitWords[i]) > 1 {
			translitWords[i] = strings.TrimSuffix(translitWords[i], "i")
		}
	}
	return strings.Join(translitWords, " ")
}

func containsStreetToken(text string) bool {
	lower := strings.ToLower(text)
	tokens := []string{" street", " st", " st.", " avenue", " ave", " road", " rd", " blvd", " boulevard", " pogh", " poghots", " poghota"}
	for _, token := range tokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func (h *Handler) handlePlaceSearch(c *gin.Context, ctx context.Context, userID, requestID, transcript, placeType string, pending *llm.PendingState, currentLat, currentLng float64, hasLocation bool, language string) bool {
	if h.maps == nil {
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    mapsUnavailableMessage(language),
		})
		return true
	}
	refLat := 0.0
	refLng := 0.0
	hasRefLocation := false
	if pending != nil && pending.FromLat != 0 && pending.FromLng != 0 {
		refLat = pending.FromLat
		refLng = pending.FromLng
		hasRefLocation = true
	} else if hasLocation {
		refLat = currentLat
		refLng = currentLng
		hasRefLocation = true
	}
	if !hasRefLocation {
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    locationUnavailableMessage(language),
		})
		return true
	}
	proximity := fmt.Sprintf("%f,%f", refLng, refLat)
	places, err := h.maps.SearchPOI(ctx, placeType, proximity, 20)
	if err != nil || len(places) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    locationNotFoundMessage(language),
		})
		return true
	}
	places = filterPlacesToYerevan(places)
	if len(places) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    outsideServiceMessage(language),
		})
		return true
	}
	queryBase := stripTaxiWords(transcript)
	if strings.TrimSpace(queryBase) == "" {
		queryBase = transcript
	}
	if filtered := filterPlacesByQuery([]string{queryBase}, places); len(filtered) > 0 {
		places = filtered
	}
	if hasRefLocation {
		sort.SliceStable(places, func(i, j int) bool {
			pi := places[i]
			pj := places[j]
			if pi.Latitude == 0 && pi.Longitude == 0 {
				return false
			}
			if pj.Latitude == 0 && pj.Longitude == 0 {
				return true
			}
			di := maps.DistanceKM(refLat, refLng, pi.Latitude, pi.Longitude)
			dj := maps.DistanceKM(refLat, refLng, pj.Latitude, pj.Longitude)
			if di == dj {
				return strings.ToLower(pi.Name) < strings.ToLower(pj.Name)
			}
			return di < dj
		})
	}
	candidates := make([]llm.Candidate, 0, len(places))
	for _, place := range places {
		candidates = append(candidates, llm.Candidate{
			Label:     place.Name,
			Address:   place.Address,
			Latitude:  place.Latitude,
			Longitude: place.Longitude,
		})
	}
	state := &llm.PendingState{
		Action:       "call_taxi",
		Step:         "choose_location",
		CandidateFor: "to",
		Candidates:   candidates,
		PlaceType:    placeType,
		Question:     buildCandidatesQuestionWithDistance(language, candidates, hasRefLocation, refLat, refLng),
	}
	h.setConversationState(userID, state)
	c.JSON(http.StatusOK, gin.H{
		"status":     "success",
		"request_id": requestID,
		"transcript": transcript,
		"action":     "ask_clarification",
		"message":    state.Question,
	})
	return true
}

func buildCandidatesQuestion(lang string, candidates []llm.Candidate) string {
	if len(candidates) == 0 {
		return clarifyAddressMessage(lang)
	}
	builder := strings.Builder{}
	builder.WriteString(chooseCandidateMessage(lang))
	builder.WriteString("\n")
	for i, candidate := range candidates {
		if i >= 20 {
			break
		}
		line := candidate.Address
		if strings.TrimSpace(candidate.Label) != "" && strings.TrimSpace(candidate.Label) != strings.TrimSpace(candidate.Address) {
			line = fmt.Sprintf("%s - %s", candidate.Label, candidate.Address)
		}
		builder.WriteString(fmt.Sprintf("%d) %s\n", i+1, line))
	}
	return strings.TrimSpace(builder.String())
}

func buildCandidatesQuestionWithDistance(lang string, candidates []llm.Candidate, hasLocation bool, lat, lng float64) string {
	if len(candidates) == 0 {
		return clarifyAddressMessage(lang)
	}
	list := buildCandidatesListWithDistance(lang, candidates, hasLocation, lat, lng)
	if strings.TrimSpace(list) == "" {
		return clarifyAddressMessage(lang)
	}
	builder := strings.Builder{}
	builder.WriteString(chooseCandidateMessage(lang))
	builder.WriteString("\n")
	builder.WriteString(list)
	return strings.TrimSpace(builder.String())
}

func buildCandidatesListWithDistance(lang string, candidates []llm.Candidate, hasLocation bool, lat, lng float64) string {
	if len(candidates) == 0 {
		return ""
	}
	builder := strings.Builder{}
	for i, candidate := range candidates {
		if i >= 20 {
			break
		}
		title := candidate.Label
		if strings.TrimSpace(title) == "" {
			title = candidate.Address
		}
		builder.WriteString(fmt.Sprintf("%d) %s\n", i+1, title))
		builder.WriteString(fmt.Sprintf("   %s\n", candidate.Address))
		if hasLocation && candidate.Latitude != 0 && candidate.Longitude != 0 {
			km := maps.DistanceKM(lat, lng, candidate.Latitude, candidate.Longitude)
			minutes := int(math.Round((km / 30.0) * 60)) // assume ~30km/h average city speed
			switch strings.ToLower(strings.TrimSpace(lang)) {
			case "ru":
				builder.WriteString(fmt.Sprintf("   ≈ %.1f км · ~%d мин\n", km, minutes))
			case "en":
				builder.WriteString(fmt.Sprintf("   ≈ %.1f km · ~%d min\n", km, minutes))
			default:
				builder.WriteString(fmt.Sprintf("   ≈ %.1f կմ · ~%d րոպե\n", km, minutes))
			}
		}
	}
	return strings.TrimSpace(builder.String())
}

func pickCandidate(candidates []llm.Candidate, answer string) *llm.Candidate {
	if len(candidates) == 0 {
		return nil
	}
	clean := normalizeText(answer)
	if clean == "" {
		return nil
	}
	if idx := parseOrdinalIndex(clean); idx > 0 && idx <= len(candidates) {
		return &candidates[idx-1]
	}
	for _, token := range strings.Fields(clean) {
		if idx, err := strconv.Atoi(token); err == nil {
			if idx >= 1 && idx <= len(candidates) {
				return &candidates[idx-1]
			}
		}
	}
	for i := range candidates {
		if strings.Contains(normalizeText(candidates[i].Address), clean) || strings.Contains(normalizeText(candidates[i].Label), clean) {
			return &candidates[i]
		}
	}
	return nil
}

func parseOrdinalIndex(text string) int {
	switch {
	case strings.Contains(text, "առաջին") || strings.Contains(text, "առաջինը") || strings.Contains(text, "arajin") || strings.Contains(text, "arajine"):
		return 1
	case strings.Contains(text, "երկրորդ") || strings.Contains(text, "երկրորդը") || strings.Contains(text, "erkrord") || strings.Contains(text, "erkrorde"):
		return 2
	case strings.Contains(text, "երրորդ") || strings.Contains(text, "երրորդը") || strings.Contains(text, "errord") || strings.Contains(text, "errorde"):
		return 3
	case strings.Contains(text, "չորրորդ") || strings.Contains(text, "չորրորդը") || strings.Contains(text, "chorord") || strings.Contains(text, "chororde"):
		return 4
	case strings.Contains(text, "հինգերորդ") || strings.Contains(text, "հինգերորդը") || strings.Contains(text, "hingerord") || strings.Contains(text, "hingerorde"):
		return 5
	default:
		return 0
	}
}

func isSelectForMe(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	phrases := []string{
		"choose for me", "select for me", "pick for me", "pick one for me", "choose one for me",
		"you choose", "you pick", "you decide", "decide for me", "decide yourself",
		"выбери за меня", "выберите за меня", "выбери мне", "выберите мне", "ты выбери",
		"вы решите", "реши за меня", "решите за меня", "реши сам", "решите сами",
		"դու ընտրիր", "դու ընտրի", "դու ընտրեք", "ընտրիր դու", "դու որոշիր", "քո ընտրությամբ",
		"ընտրիր ինձ համար", "ընտրեք ինձ համար", "ինձ համար ընտրիր",
		"yntrir", "yntrir indz hamar",
	}
	for _, phrase := range phrases {
		if strings.Contains(text, normalizeText(phrase)) {
			return true
		}
	}
	return false
}

func isValidPendingState(pending *llm.PendingState) bool {
	if pending == nil {
		return false
	}
	action := strings.TrimSpace(pending.Action)
	if action == "" {
		return false
	}
	question := strings.TrimSpace(pending.Question)
	switch action {
	case "offer_taxi", "await_intent":
		return question != ""
	case "call_taxi":
		step := strings.TrimSpace(pending.Step)
		if step == "" || question == "" {
			return false
		}
		switch step {
		case "ask_pickup", "ask_destination", "confirm", "choose_location", "ask_home_address", "ask_custom_address", "ask_address_type", "clarify_home_role", "clarify_custom_role", "await_taxi_decision":
		default:
			return false
		}
		switch step {
		case "await_taxi_decision":
			if strings.TrimSpace(pending.ResumeStep) == "" || strings.TrimSpace(pending.ResumeQuestion) == "" {
				return false
			}
		case "choose_location":
			if len(pending.Candidates) == 0 {
				return false
			}
			candidateFor := strings.TrimSpace(pending.CandidateFor)
			if candidateFor == "" {
				return false
			}
			switch candidateFor {
			case "from", "to":
			case "home":
				if !strings.EqualFold(pending.AddressTypeFrom, "home") && !strings.EqualFold(pending.AddressTypeTo, "home") {
					return false
				}
			case "custom_from", "custom_to":
				if strings.TrimSpace(pending.CustomLabel) == "" {
					return false
				}
			case "type_from":
				if strings.TrimSpace(pending.AddressTypeFrom) == "" {
					return false
				}
			case "type_to":
				if strings.TrimSpace(pending.AddressTypeTo) == "" {
					return false
				}
			default:
				return false
			}
		case "ask_custom_address", "clarify_custom_role":
			if strings.TrimSpace(pending.CustomLabel) == "" {
				return false
			}
		case "ask_address_type":
			if strings.TrimSpace(pending.AddressTypeFrom) == "" && strings.TrimSpace(pending.AddressTypeTo) == "" {
				return false
			}
		case "ask_home_address":
			if !strings.EqualFold(pending.AddressTypeFrom, "home") && !strings.EqualFold(pending.AddressTypeTo, "home") {
				return false
			}
		case "confirm":
			hasFrom := strings.TrimSpace(pending.FromAddress) != "" || strings.TrimSpace(pending.AddressTypeFrom) != ""
			hasTo := strings.TrimSpace(pending.ToAddress) != "" || strings.TrimSpace(pending.AddressTypeTo) != ""
			if !hasFrom || !hasTo {
				return false
			}
		}
		return true
	case "update_address":
		step := strings.TrimSpace(pending.Step)
		if step == "" || question == "" {
			return false
		}
		switch step {
		case "update_address_type", "choose_location":
		default:
			return false
		}
		if step == "choose_location" {
			if len(pending.Candidates) == 0 {
				return false
			}
			if strings.TrimSpace(pending.CandidateFor) != "update_type" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isLikelySelectionInput(transcript string) bool {
	clean := normalizeText(transcript)
	if clean == "" {
		return false
	}
	if parseOrdinalIndex(clean) > 0 {
		return true
	}
	for _, token := range strings.Fields(clean) {
		if _, err := strconv.Atoi(token); err == nil {
			return true
		}
	}
	return false
}

func resetConversationMessage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return "Давайте начнем сначала. Куда едем?"
	case "en":
		return "Let's start over. Where are we going?"
	default:
		return "Սկսենք նորից։ Ո՞ւր ենք գնում։"
	}
}

func mustChooseMessage(lang string, pending *llm.PendingState, hasLocation bool, lat, lng float64) string {
	list := buildCandidatesListWithDistance(lang, pending.Candidates, hasLocation, lat, lng)
	if strings.TrimSpace(list) == "" {
		return mustChooseCandidateMessage(lang)
	}
	return strings.TrimSpace(mustChooseCandidateMessage(lang) + "\n" + list)
}

func recoverDestinationFromHistory(history []llm.Message) (string, bool) {
	var selectionText string
	var selectionIndex int
	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		if msg.Role == "user" && selectionText == "" && selectionIndex == 0 {
			clean := normalizeText(msg.Content)
			if clean == "" {
				continue
			}
			if idx := parseOrdinalIndex(clean); idx > 0 {
				selectionIndex = idx
				continue
			}
			for _, token := range strings.Fields(clean) {
				if idx, err := strconv.Atoi(token); err == nil {
					selectionIndex = idx
					break
				}
			}
			if selectionIndex == 0 {
				selectionText = clean
			}
			continue
		}
		if msg.Role != "assistant" || (selectionText == "" && selectionIndex == 0) {
			continue
		}
		candidates := parseCandidatesFromMessage(msg.Content)
		if len(candidates) == 0 {
			continue
		}
		if selectionIndex > 0 && selectionIndex <= len(candidates) {
			return candidates[selectionIndex-1], true
		}
		if selectionText != "" {
			for _, candidate := range candidates {
				if strings.Contains(normalizeText(candidate), selectionText) {
					return candidate, true
				}
			}
		}
	}
	return "", false
}

func parseCandidatesFromMessage(message string) []string {
	lines := strings.Split(message, "\n")
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		parts := strings.SplitN(trimmed, ")", 2)
		if len(parts) != 2 {
			continue
		}
		number := strings.TrimSpace(parts[0])
		if _, err := strconv.Atoi(number); err != nil {
			continue
		}
		address := strings.TrimSpace(parts[1])
		if address != "" {
			result = append(result, address)
		}
	}
	return result
}

func lastPlaceIntent(history []llm.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		if msg.Role != "user" {
			continue
		}
		if placeType := detectPlaceIntent(msg.Content); placeType != "" {
			return placeType
		}
	}
	return ""
}

func (h *Handler) resolveCurrentLocation(ctx context.Context, location RequestLocation) (string, float64, float64, bool) {
	if !location.Provided {
		return "", 0, 0, false
	}
	lat := location.Lat
	lng := location.Lng
	if h.maps == nil {
		return fmt.Sprintf("%f,%f", lat, lng), lat, lng, true
	}
	address, err := h.maps.ReverseGeocode(ctx, lat, lng)
	if err != nil || strings.TrimSpace(address) == "" {
		return fmt.Sprintf("%f,%f", lat, lng), lat, lng, true
	}
	return address, lat, lng, true
}

func (h *Handler) storeUserLocation(userID string, location RequestLocation) {
	if !location.Provided || h.redis == nil || strings.TrimSpace(userID) == "" {
		return
	}
	payload := storedLocation{
		Lat:       location.Lat,
		Lng:       location.Lng,
		UpdatedAt: time.Now().Unix(),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ttl := h.cfg.ConversationTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	key := fmt.Sprintf("loc:%s", userID)
	h.redis.Set(context.Background(), key, data, ttl)
}

func (h *Handler) loadUserLocation(userID string) (RequestLocation, bool) {
	if h.redis == nil || strings.TrimSpace(userID) == "" {
		return RequestLocation{}, false
	}
	key := fmt.Sprintf("loc:%s", userID)
	raw, err := h.redis.Get(context.Background(), key).Result()
	if err != nil {
		return RequestLocation{}, false
	}
	var payload storedLocation
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return RequestLocation{}, false
	}
	if payload.Lat == 0 && payload.Lng == 0 {
		return RequestLocation{}, false
	}
	return RequestLocation{Lat: payload.Lat, Lng: payload.Lng, Provided: true}, true
}

func (h *Handler) resolveUserLocation(userID string, location RequestLocation) RequestLocation {
	if location.Provided {
		h.storeUserLocation(userID, location)
		return location
	}
	if cached, ok := h.loadUserLocation(userID); ok {
		return cached
	}
	return location
}

func (h *Handler) applyCurrentLocation(pending *llm.PendingState, addresses []models.Address, address string, lat, lng float64, language string) bool {
	if strings.TrimSpace(address) == "" {
		return false
	}
	pending.FromAddress = address
	pending.FromLat = lat
	pending.FromLng = lng
	if pending.Step == "choose_location" {
		// Keep the existing step/question/candidates; we only want to prefill the pickup.
		return true
	}
	if pending.ToAddress == "" && pending.AddressTypeTo == "" {
		pending.Step = "ask_destination"
		pending.Question = askDestinationMessage(language)
		pending.MissingFields = []string{"to_address"}
		return true
	}
	pending.Step = "confirm"
	pending.Question = buildConfirmQuestion(pending, addresses, language)
	pending.MissingFields = nil
	return true
}

func (h *Handler) applyCurrentLocationIfNeeded(pending *llm.PendingState, addresses []models.Address, hasLocation bool, address string, lat, lng float64, language string) bool {
	if pending == nil || !hasLocation {
		return false
	}
	if strings.TrimSpace(pending.FromAddress) != "" || pending.AddressTypeFrom != "" {
		return false
	}
	return h.applyCurrentLocation(pending, addresses, address, lat, lng, language)
}

// handlePendingConversation processes an existing pending state. It returns true if the request was fully handled.
func (h *Handler) handlePendingConversation(c *gin.Context, ctx context.Context, user *models.User, transcript, requestID string, pending *llm.PendingState, addresses []models.Address, history []llm.Message, currentAddr string, currentLat, currentLng float64, hasLocation bool, language string) bool {
	if pending == nil {
		return false
	}
	if pending.Action == "call_taxi" && strings.EqualFold(strings.TrimSpace(pending.Step), "await_taxi_decision") {
		if isConfirmIntent(transcript) {
			pending.Step = pending.ResumeStep
			pending.Question = pending.ResumeQuestion
			pending.ResumeStep = ""
			pending.ResumeQuestion = ""
			if pending.Step == "ask_pickup" && hasLocation {
				if h.applyCurrentLocation(pending, addresses, currentAddr, currentLat, currentLng, language) {
					h.setConversationState(user.ID, pending)
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    pending.Question,
					})
					return true
				}
			}
			if pending.Step == "confirm" && strings.TrimSpace(pending.Question) == "" {
				pending.Question = buildConfirmQuestion(pending, addresses, language)
			}
			h.setConversationState(user.ID, pending)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if isDeclineIntent(transcript) || isCancelIntent(transcript) {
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
			return true
		}
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	}
	if pending.Action == "call_taxi" && shouldInterruptTaxiFlow(pending, transcript) {
		if strings.TrimSpace(pending.ResumeStep) == "" {
			pending.ResumeStep = pending.Step
			pending.ResumeQuestion = pending.Question
		}
		pending.Step = "await_taxi_decision"
		pending.Question = pendingTaxiDecisionMessage(language)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	}
	if pending.Step == "ask_pickup" && hasLocation {
		if h.applyCurrentLocation(pending, addresses, currentAddr, currentLat, currentLng, language) {
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
	}
	switch pending.Step {
	case "choose_location":
		if isSelectForMe(transcript) {
			message := mustChooseMessage(language, pending, hasLocation, currentLat, currentLng)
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
			return true
		}
		if isAnotherChoice(transcript) {
			if pending.PlaceType != "" {
				if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, pending.PlaceType, pending, currentLat, currentLng, hasLocation, language); handled {
					return true
				}
			}
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		candidate := pickCandidate(pending.Candidates, transcript)
		if candidate == nil {
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		skipNormalization := false
		switch pending.CandidateFor {
		case "home":
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      "home",
				Label:     "home",
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
			})
			if pending.AddressTypeTo == "home" {
				pending.Step = "ask_pickup"
				pending.Question = askPickupMessage(language)
				pending.MissingFields = []string{"from_address"}
			} else {
				pending.Step = "ask_destination"
				pending.Question = askDestinationMessage(language)
				pending.MissingFields = []string{"to_address"}
			}
		case "custom_to":
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      "custom",
				Label:     pending.CustomLabel,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
			})
			pending.AddressTypeTo = "label:" + pending.CustomLabel
			pending.Step = "ask_pickup"
			pending.Question = askPickupMessage(language)
			pending.MissingFields = []string{"from_address"}
		case "custom_from":
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      "custom",
				Label:     pending.CustomLabel,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
			})
			pending.AddressTypeFrom = "label:" + pending.CustomLabel
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
		case "from":
			pending.FromAddress = candidate.Address
			pending.FromLat = candidate.Latitude
			pending.FromLng = candidate.Longitude
			if pending.ToAddress != "" {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
				break
			}
			if pending.AddressTypeTo != "" {
				if !hasAddressTypeOrLabel(addresses, pending.AddressTypeTo) {
					pending.Step = "ask_address_type"
					pending.Question = updateAddressQuestion(language, pending.AddressTypeTo)
					pending.MissingFields = []string{"to_address:" + pending.AddressTypeTo}
					skipNormalization = true
				} else {
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
					pending.MissingFields = nil
				}
				break
			}
			if len(pending.ToCandidates) == 0 && strings.TrimSpace(pending.ToQuery) != "" {
				toAddr, toLat, toLng, toCandidates, err := h.normalizeLocation(ctx, pending.ToQuery, currentLat, currentLng, hasLocation, true)
				if len(toCandidates) > 0 || errors.Is(err, errAmbiguousLocation) {
					pending.ToCandidates = toCandidates
				} else if err == nil && strings.TrimSpace(toAddr) != "" {
					pending.ToAddress = toAddr
					pending.ToLat = toLat
					pending.ToLng = toLng
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
					pending.MissingFields = nil
					break
				} else if err != nil {
					msg := locationLookupFailedMessage(language, "to")
					if errors.Is(err, errOutsideServiceArea) {
						msg = outsideServiceMessage(language)
					}
					pending.Step = "ask_destination"
					pending.Question = msg
					pending.MissingFields = []string{"to_address"}
					h.setConversationState(user.ID, pending)
					h.appendHistory(user.ID, []llm.Message{
						{Role: "user", Content: transcript},
						{Role: "assistant", Content: pending.Question},
					})
					c.JSON(http.StatusOK, gin.H{
						"status":     "success",
						"request_id": requestID,
						"transcript": transcript,
						"action":     "ask_clarification",
						"message":    pending.Question,
					})
					return true
				}
			}
			if len(pending.ToCandidates) > 0 {
				pending.Candidates = pending.ToCandidates
				pending.ToCandidates = nil
				pending.CandidateFor = "to"
				pending.Step = "choose_location"
				pending.Question = buildCandidatesQuestionWithDistance(language, pending.Candidates, hasLocation, currentLat, currentLng)
				pending.MissingFields = []string{"to_address"}
				h.setConversationState(user.ID, pending)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: pending.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    pending.Question,
				})
				return true
			}
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
		case "to":
			pending.ToAddress = candidate.Address
			pending.ToLat = candidate.Latitude
			pending.ToLng = candidate.Longitude
			if pending.FromAddress != "" {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
				break
			}
			if pending.AddressTypeFrom != "" {
				if !hasAddressTypeOrLabel(addresses, pending.AddressTypeFrom) {
					pending.Step = "ask_address_type"
					pending.Question = updateAddressQuestion(language, pending.AddressTypeFrom)
					pending.MissingFields = []string{"from_address:" + pending.AddressTypeFrom}
					skipNormalization = true
				} else {
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
					pending.MissingFields = nil
				}
				break
			}
			if hasLocation {
				pending.FromAddress = currentAddr
				pending.FromLat = currentLat
				pending.FromLng = currentLng
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			} else {
				pending.Step = "ask_pickup"
				pending.Question = askPickupMessage(language)
				pending.MissingFields = []string{"from_address"}
			}
		case "type_to":
			addrType := pending.AddressTypeTo
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      addrType,
				Label:     addrType,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
				IsDefault: true,
			})
			addresses = append(addresses, models.Address{
				Type:      addrType,
				Label:     addrType,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
				IsDefault: true,
			})
			pending.ToAddress = candidate.Address
			pending.ToLat = candidate.Latitude
			pending.ToLng = candidate.Longitude
			if pending.FromAddress == "" && pending.AddressTypeFrom != "" && !hasAddressTypeOrLabel(addresses, pending.AddressTypeFrom) {
				pending.Step = "ask_address_type"
				pending.Question = updateAddressQuestion(language, pending.AddressTypeFrom)
				pending.MissingFields = []string{"from_address:" + pending.AddressTypeFrom}
				skipNormalization = true
				break
			}
			if pending.FromAddress == "" && pending.AddressTypeFrom == "" {
				if hasLocation {
					pending.FromAddress = currentAddr
					pending.FromLat = currentLat
					pending.FromLng = currentLng
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
					pending.MissingFields = nil
				} else {
					pending.Step = "ask_pickup"
					pending.Question = askPickupMessage(language)
					pending.MissingFields = []string{"from_address"}
				}
			} else {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			}
		case "type_from":
			addrType := pending.AddressTypeFrom
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      addrType,
				Label:     addrType,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
				IsDefault: true,
			})
			addresses = append(addresses, models.Address{
				Type:      addrType,
				Label:     addrType,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
				IsDefault: true,
			})
			pending.FromAddress = candidate.Address
			pending.FromLat = candidate.Latitude
			pending.FromLng = candidate.Longitude
			if pending.ToAddress == "" && pending.AddressTypeTo != "" && !hasAddressTypeOrLabel(addresses, pending.AddressTypeTo) {
				pending.Step = "ask_address_type"
				pending.Question = updateAddressQuestion(language, pending.AddressTypeTo)
				pending.MissingFields = []string{"to_address:" + pending.AddressTypeTo}
				skipNormalization = true
				break
			}
			if pending.ToAddress == "" && pending.AddressTypeTo == "" {
				pending.Step = "ask_destination"
				pending.Question = askDestinationMessage(language)
				pending.MissingFields = []string{"to_address"}
			} else {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			}
		case "update_type":
			addrType := pending.AddressTypeTo
			if addrType == "" {
				addrType = pending.AddressTypeFrom
			}
			if addrType == "" {
				addrType = "home"
			}
			_ = h.saveAddress(user.ID, llm.SaveAddress{
				Type:      addrType,
				Label:     addrType,
				Address:   candidate.Address,
				Latitude:  candidate.Latitude,
				Longitude: candidate.Longitude,
				IsDefault: true,
			})
			h.clearConversationState(user.ID)
			message := updatedAddressMessage(language, addrType)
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
			return true
		default:
			pending.Step = "ask_pickup"
			pending.Question = askPickupMessage(language)
			pending.MissingFields = []string{"from_address"}
		}
		if skipNormalization {
			h.setConversationState(user.ID, pending)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		h.applyCurrentLocationIfNeeded(pending, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
		// Normalize next step/question after applying current location.
		hasFrom := strings.TrimSpace(pending.FromAddress) != "" || pending.AddressTypeFrom != ""
		hasTo := strings.TrimSpace(pending.ToAddress) != "" || pending.AddressTypeTo != ""
		switch {
		case hasFrom && hasTo:
			pending.Step = "confirm"
			pending.Question = buildConfirmQuestion(pending, addresses, language)
			pending.MissingFields = nil
		case !hasTo:
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
		case !hasFrom:
			pending.Step = "ask_pickup"
			pending.Question = askPickupMessage(language)
			pending.MissingFields = []string{"from_address"}
		}
		pending.Candidates = nil
		pending.CandidateFor = ""
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "ask_home_address":
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			pending.CandidateFor = "home"
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    msg,
			})
			return true
		}
		if len(candidates) == 0 && address != "" {
			candidates = []llm.Candidate{{
				Label:     address,
				Address:   address,
				Latitude:  lat,
				Longitude: lng,
			}}
		}
		pending.Step = "choose_location"
		pending.CandidateFor = "home"
		pending.Candidates = candidates
		pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "ask_address_type":
		addrType := pending.AddressTypeTo
		role := "to"
		if addrType == "" {
			addrType = pending.AddressTypeFrom
			role = "from"
		}
		if addrType == "" {
			addrType = "home"
		}
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			if role == "from" {
				pending.CandidateFor = "type_from"
			} else {
				pending.CandidateFor = "type_to"
			}
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    msg,
			})
			return true
		}
		if len(candidates) == 0 && address != "" {
			candidates = []llm.Candidate{{
				Label:     address,
				Address:   address,
				Latitude:  lat,
				Longitude: lng,
			}}
		}
		_ = h.saveAddress(user.ID, llm.SaveAddress{
			Type:      addrType,
			Label:     addrType,
			Address:   candidates[0].Address,
			Latitude:  candidates[0].Latitude,
			Longitude: candidates[0].Longitude,
			IsDefault: true,
		})
		addresses = append(addresses, models.Address{
			Type:      addrType,
			Label:     addrType,
			Address:   candidates[0].Address,
			Latitude:  candidates[0].Latitude,
			Longitude: candidates[0].Longitude,
			IsDefault: true,
		})
		if role == "from" {
			pending.AddressTypeFrom = addrType
			pending.FromAddress = candidates[0].Address
			pending.FromLat = candidates[0].Latitude
			pending.FromLng = candidates[0].Longitude
			if pending.ToAddress == "" && pending.AddressTypeTo == "" {
				pending.Step = "ask_destination"
				pending.Question = askDestinationMessage(language)
				pending.MissingFields = []string{"to_address"}
			} else {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			}
		} else {
			pending.AddressTypeTo = addrType
			pending.ToAddress = candidates[0].Address
			pending.ToLat = candidates[0].Latitude
			pending.ToLng = candidates[0].Longitude
			if pending.FromAddress == "" && pending.AddressTypeFrom == "" {
				if hasLocation {
					pending.FromAddress = currentAddr
					pending.FromLat = currentLat
					pending.FromLng = currentLng
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
					pending.MissingFields = nil
				} else {
					pending.Step = "ask_pickup"
					pending.Question = askPickupMessage(language)
					pending.MissingFields = []string{"from_address"}
				}
			} else {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			}
		}
		pending.Candidates = nil
		pending.CandidateFor = ""
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "update_address_type":
		addrType := pending.AddressTypeTo
		if addrType == "" {
			addrType = pending.AddressTypeFrom
		}
		if addrType == "" {
			addrType = "home"
		}
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if isConfirmIntent(transcript) || isDeclineIntent(transcript) {
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			pending.CandidateFor = "update_type"
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			pending.Question = msg
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    msg,
			})
			return true
		}
		if strings.TrimSpace(address) == "" {
			pending.Question = locationNotFoundMessage(language)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		_ = h.saveAddress(user.ID, llm.SaveAddress{
			Type:      addrType,
			Label:     addrType,
			Address:   address,
			Latitude:  lat,
			Longitude: lng,
			IsDefault: true,
		})
		h.clearConversationState(user.ID)
		message := updatedAddressMessage(language, addrType)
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
		return true
	case "ask_custom_address":
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			if pending.CustomRole == "from" {
				pending.CandidateFor = "custom_from"
			} else {
				pending.CandidateFor = "custom_to"
			}
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    msg,
			})
			return true
		}
		if len(candidates) == 0 && address != "" {
			candidates = []llm.Candidate{{
				Label:     address,
				Address:   address,
				Latitude:  lat,
				Longitude: lng,
			}}
		}
		pending.Step = "choose_location"
		if pending.CustomRole == "from" {
			pending.CandidateFor = "custom_from"
		} else {
			pending.CandidateFor = "custom_to"
		}
		pending.Candidates = candidates
		pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "clarify_home_role":
		role := resolveCustomRole(transcript)
		if role == "" {
			role = "to"
		}
		if role == "from" {
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
			pending.AddressTypeFrom = "home"
		} else {
			pending.Step = "ask_pickup"
			pending.Question = askPickupMessage(language)
			pending.MissingFields = []string{"from_address"}
			pending.AddressTypeTo = "home"
		}
		h.applyCurrentLocationIfNeeded(pending, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "clarify_custom_role":
		role := resolveCustomRole(transcript)
		if role == "" {
			role = "to"
		}
		pending.CustomRole = role
		if hasAddressLabel(addresses, pending.CustomLabel) {
			if role == "from" {
				pending.AddressTypeFrom = "label:" + pending.CustomLabel
				pending.Step = "ask_destination"
				pending.Question = askDestinationMessage(language)
				pending.MissingFields = []string{"to_address"}
			} else {
				pending.AddressTypeTo = "label:" + pending.CustomLabel
				pending.Step = "ask_pickup"
				pending.Question = askPickupMessage(language)
				pending.MissingFields = []string{"from_address"}
			}
			h.applyCurrentLocationIfNeeded(pending, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
			h.setConversationState(user.ID, pending)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		pending.Step = "ask_custom_address"
		pending.Question = askAddressLabelMessage(language, pending.CustomLabel)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "ask_pickup":
		if pending.ToAddress == "" && pending.AddressTypeTo == "" {
			if recovered, ok := recoverDestinationFromHistory(history); ok {
				pending.ToAddress = recovered
			}
		}
		if placeType := detectPlaceIntent(transcript); placeType != "" {
			if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, placeType, pending, currentLat, currentLng, hasLocation, language); handled {
				return true
			}
		}
		if homeIntent := detectHomeIntent(transcript); homeIntent == "from" {
			if hasAddressType(addresses, "home") {
				pending.AddressTypeFrom = "home"
				if pending.ToAddress == "" && pending.AddressTypeTo == "" {
					if pending.PlaceType == "" {
						pending.PlaceType = lastPlaceIntent(history)
					}
					if pending.PlaceType != "" {
						if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, pending.PlaceType, pending, currentLat, currentLng, hasLocation, language); handled {
							return true
						}
					}
					pending.Step = "ask_destination"
					pending.Question = askDestinationMessage(language)
					pending.MissingFields = []string{"to_address"}
				} else {
					pending.Step = "confirm"
					pending.Question = buildConfirmQuestion(pending, addresses, language)
				}
				h.setConversationState(user.ID, pending)
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: pending.Question},
				})
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    pending.Question,
				})
				return true
			}
			state := &llm.PendingState{
				Question:        updateAddressQuestion(language, "home"),
				Action:          "call_taxi",
				Step:            "ask_home_address",
				MissingFields:   []string{"from_address:home"},
				AddressTypeFrom: "home",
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
			return true
		}
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if isConfirmIntent(transcript) || isDeclineIntent(transcript) {
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    askPickupMessage(language),
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			pending.CandidateFor = "from"
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    specifyPickupAddressMessage(language),
			})
			return true
		}
		pending.FromAddress = address
		pending.FromLat = lat
		pending.FromLng = lng
		if pending.ToAddress == "" && pending.AddressTypeTo == "" {
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
			h.setConversationState(user.ID, pending)
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		pending.Step = "confirm"
		pending.Question = buildConfirmQuestion(pending, addresses, language)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "ask_destination":
		if placeType := detectPlaceIntent(transcript); placeType != "" {
			if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, placeType, pending, currentLat, currentLng, hasLocation, language); handled {
				return true
			}
		}
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if isConfirmIntent(transcript) || isDeclineIntent(transcript) {
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    askDestinationMessage(language),
			})
			return true
		}
		address, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
		if errors.Is(err, errAmbiguousLocation) {
			pending.Step = "choose_location"
			pending.CandidateFor = "to"
			pending.Candidates = candidates
			pending.Question = buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng)
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if err != nil {
			msg := locationNotFoundMessage(language)
			if errors.Is(err, errOutsideServiceArea) {
				msg = outsideServiceMessage(language)
			}
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    msg,
			})
			return true
		}
		pending.ToAddress = address
		pending.ToLat = lat
		pending.ToLng = lng
		pending.Step = "confirm"
		pending.Question = buildConfirmQuestion(pending, addresses, language)
		h.setConversationState(user.ID, pending)
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pending.Question},
		})
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    pending.Question,
		})
		return true
	case "confirm":
		if isQuestionLike(transcript) {
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: pending.Question},
			})
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if pending.FromAddress == "" && pending.AddressTypeFrom == "" {
			if h.applyCurrentLocationIfNeeded(pending, addresses, hasLocation, currentAddr, currentLat, currentLng, language) {
				pending.Step = "confirm"
				pending.Question = buildConfirmQuestion(pending, addresses, language)
				pending.MissingFields = nil
			} else {
				pending.Step = "ask_pickup"
				pending.Question = askPickupMessage(language)
				pending.MissingFields = []string{"from_address"}
				h.setConversationState(user.ID, pending)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    pending.Question,
				})
				return true
			}
		}
		if pending.ToAddress == "" && pending.AddressTypeTo == "" {
			pending.Step = "ask_destination"
			pending.Question = askDestinationMessage(language)
			pending.MissingFields = []string{"to_address"}
			h.setConversationState(user.ID, pending)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    pending.Question,
			})
			return true
		}
		if isConfirmIntent(transcript) {
			decision := llm.Decision{
				Action:          "call_taxi",
				FromAddress:     pending.FromAddress,
				ToAddress:       pending.ToAddress,
				AddressTypeFrom: pending.AddressTypeFrom,
				AddressTypeTo:   pending.AddressTypeTo,
			}
			fromAddr, toAddr, _, err := h.resolveAddresses(addresses, decision, language)
			if err != nil {
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    err.Error(),
				})
				return true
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
				return true
			}
			result, err := h.taxi.CallTaxi(ctx, fromAddr, toAddr)
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": "taxi provider error"})
				return true
			}
			if err := h.createTaxiOrder(user, fromAddr, toAddr, result.OrderNumber, requestID, transcript, language, result.ETA); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to store order"})
				return true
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
			return true
		}
		if isDeclineIntent(transcript) {
			h.clearConversationState(user.ID)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "reply_user",
				"message":    okMessage(language),
			})
			return true
		}
		h.setConversationState(user.ID, pending)
		confirmMsg := buildConfirmQuestion(pending, addresses, language)
		c.JSON(http.StatusOK, gin.H{
			"status":     "success",
			"request_id": requestID,
			"transcript": transcript,
			"action":     "ask_clarification",
			"message":    confirmMsg,
		})
		return true
	}
	return false
}

func (h *Handler) handleLLMOnly(c *gin.Context, ctx context.Context, user *models.User, transcript, requestID string, location RequestLocation, addresses []models.Address, history []llm.Message, currentAddr string, currentLat, currentLng float64, hasLocation bool, language string) {
	pending, _ := h.getConversationState(user.ID)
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
	// If user issues a new taxi request while we have pending state, reset and treat it as a new flow.
	if pending != nil && isTaxiIntent(transcript) && !isQuestionLike(transcript) {
		h.clearConversationState(user.ID)
		pending = nil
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
	// Early: detect explicit "from ... to ..." phrasing and resolve both.
	if h.handleExplicitFromTo(c, ctx, user, transcript, requestID, addresses, currentAddr, currentLat, currentLng, hasLocation, language) {
		return
	}
	// Early handle: custom person/kinship labels before anything else.
	if label := detectCustomHomeLabel(transcript, addresses); label != "" {
		h.clearConversationState(user.ID)
		role := ""
		if explicitFromIntent(transcript) {
			role = "from"
		} else {
			role = "to"
		}
		if hasAddressLabel(addresses, label) {
			state := &llm.PendingState{
				Action:      "call_taxi",
				CustomLabel: label,
				CustomRole:  role,
			}
			if role == "from" {
				state.AddressTypeFrom = "label:" + label
				state.Step = "ask_destination"
				state.Question = askDestinationMessage(language)
				state.MissingFields = []string{"to_address"}
			} else {
				state.AddressTypeTo = "label:" + label
				state.Step = "ask_pickup"
				state.Question = askPickupMessage(language)
				state.MissingFields = []string{"from_address"}
				if hasLocation && h.applyCurrentLocation(state, addresses, currentAddr, currentLat, currentLng, language) {
					state.Step = "confirm"
					state.Question = buildConfirmQuestion(state, addresses, language)
					state.MissingFields = nil
				}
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
	if h.handlePendingConversation(c, ctx, user, transcript, requestID, pending, addresses, history, currentAddr, currentLat, currentLng, hasLocation, language) {
		return
	}
	// Short-circuit: if user asks for a known address type (home/work/gym) but it's not saved, ask once and save it.
	if addrType, role := detectSavedAddressIntent(transcript); addrType != "" {
		if !hasAddressType(addresses, addrType) {
			state := &llm.PendingState{
				Action:   "call_taxi",
				Step:     "ask_address_type",
				Question: updateAddressQuestion(language, addrType),
			}
			if role == "from" {
				state.AddressTypeFrom = addrType
				state.MissingFields = []string{"from_address:" + addrType}
			} else {
				state.AddressTypeTo = addrType
				state.MissingFields = []string{"to_address:" + addrType}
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
		// Address exists, set up pending with the type.
		state := &llm.PendingState{
			Action: "call_taxi",
		}
		if role == "from" {
			state.AddressTypeFrom = addrType
			state.Step = "ask_destination"
			state.Question = askDestinationMessage(language)
			state.MissingFields = []string{"to_address"}
		} else {
			state.AddressTypeTo = addrType
			state.Step = "ask_pickup"
			if !h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language) {
				state.Question = askPickupMessage(language)
				state.MissingFields = []string{"from_address"}
			} else {
				state.Step = "confirm"
				state.Question = buildConfirmQuestion(state, addresses, language)
				state.MissingFields = nil
			}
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
	customLabelHint := detectCustomHomeLabel(transcript, addresses)
	homeIntent := detectHomeIntent(transcript)
	taxiIntent := isTaxiIntent(transcript)
	if placeType := detectPlaceIntent(transcript); placeType != "" && h.maps != nil {
		if handled := h.handlePlaceSearch(c, ctx, user.ID, requestID, transcript, placeType, nil, currentLat, currentLng, hasLocation, language); handled {
			return
		}
	}
	if taxiIntent {
		label := customLabelHint
		if label == "" && homeIntent != "to" {
			label = detectCustomHomeLabel(transcript, addresses)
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
	decision, err := h.llm.Decide(ctx, llm.Input{
		Transcript:   transcript,
		UserPhone:    user.Phone,
		Addresses:    mapAddressContext(addresses),
		Pending:      nil,
		History:      history,
		ForceNonTaxi: false,
		Language:     language,
	})
	if err != nil {
		log.Printf("LLM error: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "failed to understand request"})
		return
	}
	// Sanitize labels from LLM
	cleanLabel := func(val string) string {
		if !strings.HasPrefix(val, "label:") {
			return val
		}
		l := strings.TrimPrefix(val, "label:")
		if isNonNameLabel(l) {
			return ""
		}
		return val
	}
	decision.AddressTypeFrom = cleanLabel(decision.AddressTypeFrom)
	decision.AddressTypeTo = cleanLabel(decision.AddressTypeTo)
	if decision.SaveAddress != nil {
		decision.SaveAddress.Label = strings.TrimSpace(decision.SaveAddress.Label)
		if decision.SaveAddress.Type == "custom" && isNonNameLabel(decision.SaveAddress.Label) {
			decision.SaveAddress = nil
		}
	}
	if homeIntent == "to" && decision.AddressTypeTo == "" && decision.ToAddress == "" {
		decision.AddressTypeTo = "home"
	}
	if homeIntent == "from" && decision.AddressTypeFrom == "" && decision.FromAddress == "" {
		decision.AddressTypeFrom = "home"
	}
	h.setDebug(user.ID, buildDecisionDebug(decision))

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
			response["message"] = clarifyAddressMessage(language)
		case "call_taxi":
			response["message"] = clarifyAddressMessage(language)
		case "reply_user":
			response["message"] = offerTaxiQuestion(language)
		default:
			response["message"] = clarifyAddressMessage(language)
		}
	}

	switch decision.Action {
	case "reply_user", "ask_clarification":
		missing := []string(nil)
		missingRole := ""
		if decision.Action == "ask_clarification" && len(decision.MissingFields) > 0 {
			missing = decision.MissingFields
			if hasLocation {
				filtered := make([]string, 0, len(missing))
				for _, field := range missing {
					if strings.HasPrefix(field, "from_address") {
						continue
					}
					filtered = append(filtered, field)
				}
				missing = filtered
			}
			if len(missing) == 1 {
				switch {
				case strings.HasPrefix(missing[0], "from_address"):
					response["message"] = askPickupMessage(language)
					missingRole = "from"
				case strings.HasPrefix(missing[0], "to_address"):
					response["message"] = askDestinationMessage(language)
					missingRole = "to"
				}
			}
		}
		role := ""
		if decision.Action == "ask_clarification" {
			role = missingRole
			if role == "" && taxiIntent {
				role = "to"
			}
		}
		pendingSet := false
		if decision.Action == "ask_clarification" && role != "" && !isQuestionLike(transcript) && !isConfirmIntent(transcript) && !isDeclineIntent(transcript) {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:          "call_taxi",
					Step:            "choose_location",
					CandidateFor:    role,
					Candidates:      candidates,
					Question:        buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
					FromAddress:     decision.FromAddress,
					ToAddress:       decision.ToAddress,
					AddressTypeFrom: decision.AddressTypeFrom,
					AddressTypeTo:   decision.AddressTypeTo,
				}
				if role == "to" {
					h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				}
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
			if err == nil && strings.TrimSpace(addr) != "" {
				state := &llm.PendingState{
					Action:          "call_taxi",
					FromAddress:     decision.FromAddress,
					ToAddress:       decision.ToAddress,
					AddressTypeFrom: decision.AddressTypeFrom,
					AddressTypeTo:   decision.AddressTypeTo,
				}
				if role == "to" {
					state.ToAddress = addr
					state.ToLat = lat
					state.ToLng = lng
				} else {
					state.FromAddress = addr
					state.FromLat = lat
					state.FromLng = lng
				}
				h.applyCurrentLocationIfNeeded(state, addresses, hasLocation, currentAddr, currentLat, currentLng, language)
				hasFrom := strings.TrimSpace(state.FromAddress) != "" || state.AddressTypeFrom != ""
				hasTo := strings.TrimSpace(state.ToAddress) != "" || state.AddressTypeTo != ""
				switch {
				case hasFrom && hasTo:
					state.Step = "confirm"
					state.Question = buildConfirmQuestion(state, addresses, language)
					state.MissingFields = nil
				case !hasTo:
					state.Step = "ask_destination"
					state.Question = askDestinationMessage(language)
					state.MissingFields = []string{"to_address"}
				case !hasFrom:
					state.Step = "ask_pickup"
					state.Question = askPickupMessage(language)
					state.MissingFields = []string{"from_address"}
				}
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
			if err != nil && !errors.Is(err, errAmbiguousLocation) {
				if errors.Is(err, errOutsideServiceArea) {
					response["message"] = outsideServiceMessage(language)
				} else {
					response["message"] = locationNotFoundMessage(language)
				}
				state := &llm.PendingState{
					Action:          "call_taxi",
					FromAddress:     decision.FromAddress,
					ToAddress:       decision.ToAddress,
					AddressTypeFrom: decision.AddressTypeFrom,
					AddressTypeTo:   decision.AddressTypeTo,
				}
				if role == "to" {
					state.Step = "ask_destination"
					state.MissingFields = []string{"to_address"}
				} else {
					state.Step = "ask_pickup"
					state.MissingFields = []string{"from_address"}
				}
				state.Question = response["message"].(string)
				h.setConversationState(user.ID, state)
				pendingSet = true
			}
		}
		if decision.Action == "ask_clarification" && role != "" && !pendingSet {
			state := &llm.PendingState{
				Action:          "call_taxi",
				FromAddress:     decision.FromAddress,
				ToAddress:       decision.ToAddress,
				AddressTypeFrom: decision.AddressTypeFrom,
				AddressTypeTo:   decision.AddressTypeTo,
				Question:        response["message"].(string),
			}
			if role == "to" {
				state.Step = "ask_destination"
				state.MissingFields = []string{"to_address"}
			} else {
				state.Step = "ask_pickup"
				state.MissingFields = []string{"from_address"}
			}
			h.setConversationState(user.ID, state)
		}
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: response["message"].(string)},
		})
		c.JSON(http.StatusOK, response)
		return
	case "list_addresses":
		response["addresses"] = addresses
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: response["message"].(string)},
		})
		c.JSON(http.StatusOK, response)
		return
	case "set_default_address":
		if decision.AddressTypeFrom == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "address type required"})
			return
		}
		if err := h.setDefaultAddress(user.ID, decision.AddressTypeFrom); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: response["message"].(string)},
		})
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
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: response["message"].(string)},
		})
		c.JSON(http.StatusOK, response)
		return
	case "call_taxi":
		var normalizedFromLat, normalizedFromLng float64
		var normalizedToLat, normalizedToLng float64
		if decision.AddressTypeTo == "custom" && strings.TrimSpace(decision.ToAddress) != "" && !hasAddressLabel(addresses, decision.ToAddress) && !isLikelyCustomLabel(decision.ToAddress, addresses) {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, decision.ToAddress, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:          "call_taxi",
					Step:            "choose_location",
					CandidateFor:    "to",
					Candidates:      candidates,
					Question:        buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
					FromAddress:     decision.FromAddress,
					AddressTypeFrom: decision.AddressTypeFrom,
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
			if err != nil {
				msg := addressNotFoundNearbyMessage(language)
				if errors.Is(err, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				response["action"] = "ask_clarification"
				response["message"] = msg
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: msg},
				})
				c.JSON(http.StatusOK, response)
				return
			}
			if strings.TrimSpace(addr) != "" {
				decision.ToAddress = addr
				decision.AddressTypeTo = ""
				normalizedToLat = lat
				normalizedToLng = lng
				response["to_address"] = addr
			}
		}
		if decision.AddressTypeFrom == "custom" && strings.TrimSpace(decision.FromAddress) != "" && !hasAddressLabel(addresses, decision.FromAddress) && !isLikelyCustomLabel(decision.FromAddress, addresses) {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, decision.FromAddress, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:          "call_taxi",
					Step:            "choose_location",
					CandidateFor:    "from",
					Candidates:      candidates,
					Question:        buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
					ToAddress:       decision.ToAddress,
					AddressTypeTo:   decision.AddressTypeTo,
					AddressTypeFrom: decision.AddressTypeFrom,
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
			if err != nil {
				msg := addressNotFoundNearbyMessage(language)
				if errors.Is(err, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				response["action"] = "ask_clarification"
				response["message"] = msg
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: msg},
				})
				c.JSON(http.StatusOK, response)
				return
			}
			if strings.TrimSpace(addr) != "" {
				decision.FromAddress = addr
				decision.AddressTypeFrom = ""
				normalizedFromLat = lat
				normalizedFromLng = lng
				response["from_address"] = addr
			}
		}
		if decision.AddressTypeTo == "" && strings.TrimSpace(decision.ToAddress) != "" {
			addr, lat, lng, candidates, err := h.normalizeLocation(ctx, decision.ToAddress, currentLat, currentLng, hasLocation, true)
			if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:          "call_taxi",
					Step:            "choose_location",
					CandidateFor:    "to",
					Candidates:      candidates,
					Question:        buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
					FromAddress:     decision.FromAddress,
					AddressTypeFrom: decision.AddressTypeFrom,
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
			if err != nil {
				msg := addressNotFoundNearbyMessage(language)
				if errors.Is(err, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				response["action"] = "ask_clarification"
				response["message"] = msg
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: msg},
				})
				c.JSON(http.StatusOK, response)
				return
			}
			if strings.TrimSpace(addr) != "" {
				decision.ToAddress = addr
				normalizedToLat = lat
				normalizedToLng = lng
				response["to_address"] = addr
			}
		}
		if decision.AddressTypeFrom == "" && strings.TrimSpace(decision.FromAddress) != "" {
			if !strings.EqualFold(strings.TrimSpace(decision.FromAddress), strings.TrimSpace(currentAddr)) {
				addr, lat, lng, candidates, err := h.normalizeLocation(ctx, decision.FromAddress, currentLat, currentLng, hasLocation, true)
				if len(candidates) > 0 || errors.Is(err, errAmbiguousLocation) {
					state := &llm.PendingState{
						Action:          "call_taxi",
						Step:            "choose_location",
						CandidateFor:    "from",
						Candidates:      candidates,
						Question:        buildCandidatesQuestionWithDistance(language, candidates, hasLocation, currentLat, currentLng),
						ToAddress:       decision.ToAddress,
						ToLat:           normalizedToLat,
						ToLng:           normalizedToLng,
						AddressTypeTo:   decision.AddressTypeTo,
						AddressTypeFrom: decision.AddressTypeFrom,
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
				if err != nil {
					msg := addressNotFoundNearbyMessage(language)
					if errors.Is(err, errOutsideServiceArea) {
						msg = outsideServiceMessage(language)
					}
					response["action"] = "ask_clarification"
					response["message"] = msg
					h.appendHistory(user.ID, []llm.Message{
						{Role: "user", Content: transcript},
						{Role: "assistant", Content: msg},
					})
					c.JSON(http.StatusOK, response)
					return
				}
				if strings.TrimSpace(addr) != "" {
					decision.FromAddress = addr
					normalizedFromLat = lat
					normalizedFromLng = lng
					response["from_address"] = addr
				}
			}
		}
		if decision.ToAddress == "" && decision.AddressTypeTo == "" {
			if addr, _, _, candidates, err := h.normalizeLocation(ctx, transcript, currentLat, currentLng, hasLocation, true); err == nil || errors.Is(err, errAmbiguousLocation) {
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
				if strings.TrimSpace(addr) != "" {
					decision.ToAddress = addr
				}
			}
		}
		if decision.FromAddress == "" && decision.AddressTypeFrom == "" && hasLocation {
			decision.FromAddress = currentAddr
			decision.AddressTypeFrom = ""
		}
		fromAddress, toAddress, missingFields, err := h.resolveAddresses(addresses, decision, language)
		if err != nil || len(missingFields) > 0 {
			msg := clarifyAddressMessage(language)
			if err != nil {
				msg = err.Error()
			} else if len(missingFields) > 0 {
				if strings.HasPrefix(missingFields[0], "from_address") {
					msg = missingAddressMessage(language, decision.AddressTypeFrom, "from")
				} else {
					msg = missingAddressMessage(language, decision.AddressTypeTo, "to")
				}
			}
			if len(missingFields) > 0 && hasLocation {
				filtered := make([]string, 0, len(missingFields))
				for _, field := range missingFields {
					if strings.HasPrefix(field, "from_address") {
						continue
					}
					filtered = append(filtered, field)
				}
				missingFields = filtered
				decision.FromAddress = currentAddr
				decision.AddressTypeFrom = ""
				var missingFields2 []string
				var err2 error
				fromAddress, toAddress, missingFields2, err2 = h.resolveAddresses(addresses, decision, language)
				if err2 == nil && len(missingFields2) == 0 {
					missingFields = nil
					err = nil
				} else {
					missingFields = missingFields2
					if err2 != nil {
						msg = err2.Error()
					}
				}
			}
			if err != nil || len(missingFields) > 0 {
				response["action"] = "ask_clarification"
				response["message"] = msg
				h.appendHistory(user.ID, []llm.Message{
					{Role: "user", Content: transcript},
					{Role: "assistant", Content: msg},
				})
				c.JSON(http.StatusOK, response)
				return
			}
		}
		if addressesEqual(fromAddress, toAddress) {
			msg := sameAddressMessage(language)
			response["action"] = "ask_clarification"
			response["message"] = msg
			h.appendHistory(user.ID, []llm.Message{
				{Role: "user", Content: transcript},
				{Role: "assistant", Content: msg},
			})
			c.JSON(http.StatusOK, response)
			return
		}
		pendingState := &llm.PendingState{
			Action:          "call_taxi",
			FromAddress:     fromAddress,
			ToAddress:       toAddress,
			AddressTypeFrom: decision.AddressTypeFrom,
			AddressTypeTo:   decision.AddressTypeTo,
			Step:            "confirm",
			FromLat:         normalizedFromLat,
			FromLng:         normalizedFromLng,
			ToLat:           normalizedToLat,
			ToLng:           normalizedToLng,
		}
		pendingState.Question = buildConfirmQuestion(pendingState, addresses, language)
		h.setConversationState(user.ID, pendingState)
		response["action"] = "ask_clarification"
		response["message"] = pendingState.Question
		h.appendHistory(user.ID, []llm.Message{
			{Role: "user", Content: transcript},
			{Role: "assistant", Content: pendingState.Question},
		})
		c.JSON(http.StatusOK, response)
		return
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported action"})
		return
	}
}

func (h *Handler) handleExplicitFromTo(c *gin.Context, ctx context.Context, user *models.User, transcript, requestID string, addresses []models.Address, currentAddr string, currentLat, currentLng float64, hasLocation bool, language string) bool {
	if fromText, toText := extractFromToWithLanguage(transcript, language); fromText != "" && toText != "" && h.maps != nil {
		fromType := ""
		if fromText != currentLocationToken {
			fromType, _ = detectSavedAddressIntent("from " + fromText)
		}
		toType, _ := detectSavedAddressIntent("to " + toText)
		if fromText == currentLocationToken {
			if toType != "" {
				state := &llm.PendingState{
					Action:        "call_taxi",
					AddressTypeTo: toType,
				}
				if hasLocation {
					fromAddr := strings.TrimSpace(currentAddr)
					if fromAddr == "" {
						fromAddr = fmt.Sprintf("%f,%f", currentLat, currentLng)
					}
					state.FromAddress = fromAddr
					state.FromLat = currentLat
					state.FromLng = currentLng
				}
				if !hasAddressTypeOrLabel(addresses, toType) {
					state.Step = "ask_address_type"
					state.Question = updateAddressQuestion(language, toType)
					state.MissingFields = []string{"to_address:" + toType}
				} else if strings.TrimSpace(state.FromAddress) == "" {
					state.Step = "ask_pickup"
					state.Question = askPickupMessage(language)
					state.MissingFields = []string{"from_address"}
				} else {
					state.Step = "confirm"
					state.Question = buildConfirmQuestion(state, addresses, language)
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
				return true
			}
			toAddr, toLat, toLng, toCandidates, errTo := h.normalizeLocation(ctx, toText, currentLat, currentLng, hasLocation, true)
			if len(toCandidates) > 0 || errors.Is(errTo, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   toCandidates,
					Question:     buildCandidatesQuestionWithDistance(language, toCandidates, hasLocation, currentLat, currentLng),
					ToQuery:      toText,
				}
				if hasLocation {
					fromAddr := strings.TrimSpace(currentAddr)
					if fromAddr == "" {
						fromAddr = fmt.Sprintf("%f,%f", currentLat, currentLng)
					}
					state.FromAddress = fromAddr
					state.FromLat = currentLat
					state.FromLng = currentLng
				}
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return true
			}
			if errTo != nil {
				msg := locationLookupFailedMessage(language, "to")
				if errors.Is(errTo, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return true
			}
			if hasLocation {
				fromAddr := strings.TrimSpace(currentAddr)
				if fromAddr == "" {
					fromAddr = fmt.Sprintf("%f,%f", currentLat, currentLng)
				}
				state := &llm.PendingState{
					Action:      "call_taxi",
					FromAddress: fromAddr,
					FromLat:     currentLat,
					FromLng:     currentLng,
					ToAddress:   toAddr,
					ToLat:       toLat,
					ToLng:       toLng,
					Step:        "confirm",
				}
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
				return true
			}
			state := &llm.PendingState{
				Action:        "call_taxi",
				ToAddress:     toAddr,
				ToLat:         toLat,
				ToLng:         toLng,
				Step:          "ask_pickup",
				Question:      askPickupMessage(language),
				MissingFields: []string{"from_address"},
			}
			h.setConversationState(user.ID, state)
			c.JSON(http.StatusOK, gin.H{
				"status":     "success",
				"request_id": requestID,
				"transcript": transcript,
				"action":     "ask_clarification",
				"message":    state.Question,
			})
			return true
		}
		if fromType == "" && toType == "" {
			// Resolve FROM
			fromAddr, fromLat, fromLng, fromCandidates, errFrom := h.normalizeLocation(ctx, fromText, currentLat, currentLng, hasLocation, true)
			if len(fromCandidates) > 0 || errors.Is(errFrom, errAmbiguousLocation) {
				// Try to resolve destination too so we can confirm right after pickup is chosen.
				var toAddr string
				var toLat, toLng float64
				var toCandidates []llm.Candidate
				if toAddrCandidate, tLat, tLng, candidates, errTo := h.normalizeLocation(ctx, toText, currentLat, currentLng, hasLocation, true); errTo == nil && len(candidates) == 0 && toAddrCandidate != "" {
					toAddr = toAddrCandidate
					toLat = tLat
					toLng = tLng
				} else if len(candidates) > 0 || errors.Is(errTo, errAmbiguousLocation) {
					toCandidates = candidates
				}
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "from",
					Candidates:   fromCandidates,
					Question:     buildCandidatesQuestionWithDistance(language, fromCandidates, hasLocation, currentLat, currentLng),
					ToAddress:    toAddr,
					ToLat:        toLat,
					ToLng:        toLng,
					ToQuery:      toText,
					ToCandidates: toCandidates,
				}
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return true
			}
			if errFrom != nil {
				msg := locationLookupFailedMessage(language, "from")
				if errors.Is(errFrom, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return true
			}
			// Resolve TO
			toAddr, toLat, toLng, toCandidates, errTo := h.normalizeLocation(ctx, toText, currentLat, currentLng, hasLocation, true)
			if len(toCandidates) > 0 || errors.Is(errTo, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   toCandidates,
					Question:     buildCandidatesQuestionWithDistance(language, toCandidates, hasLocation, currentLat, currentLng),
					ToQuery:      toText,
				}
				// Keep from resolved
				state.FromAddress = fromAddr
				state.FromLat = fromLat
				state.FromLng = fromLng
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return true
			}
			if errTo != nil {
				msg := locationLookupFailedMessage(language, "to")
				if errors.Is(errTo, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return true
			}
			// Both resolved
			state := &llm.PendingState{
				Action:      "call_taxi",
				FromAddress: fromAddr,
				FromLat:     fromLat,
				FromLng:     fromLng,
				ToAddress:   toAddr,
				ToLat:       toLat,
				ToLng:       toLng,
				Step:        "confirm",
			}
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
			return true
		}

		var (
			fromAddr       string
			fromLat        float64
			fromLng        float64
			toAddr         string
			toLat          float64
			toLng          float64
			fromCandidates []llm.Candidate
			toCandidates   []llm.Candidate
		)
		if fromType == "" {
			var errFrom error
			fromAddr, fromLat, fromLng, fromCandidates, errFrom = h.normalizeLocation(ctx, fromText, currentLat, currentLng, hasLocation, true)
			if len(fromCandidates) > 0 || errors.Is(errFrom, errAmbiguousLocation) {
				var toCandidates []llm.Candidate
				var toAddr string
				var toLat, toLng float64
				if toType == "" {
					if toAddrCandidate, tLat, tLng, candidates, errTo := h.normalizeLocation(ctx, toText, currentLat, currentLng, hasLocation, true); errTo == nil && len(candidates) == 0 && toAddrCandidate != "" {
						toAddr = toAddrCandidate
						toLat = tLat
						toLng = tLng
					} else if len(candidates) > 0 || errors.Is(errTo, errAmbiguousLocation) {
						toCandidates = candidates
					}
				}
				state := &llm.PendingState{
					Action:        "call_taxi",
					Step:          "choose_location",
					CandidateFor:  "from",
					Candidates:    fromCandidates,
					Question:      buildCandidatesQuestionWithDistance(language, fromCandidates, hasLocation, currentLat, currentLng),
					ToAddress:     toAddr,
					ToLat:         toLat,
					ToLng:         toLng,
					ToQuery:       toText,
					ToCandidates:  toCandidates,
					AddressTypeTo: toType,
				}
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return true
			}
			if errFrom != nil {
				msg := locationLookupFailedMessage(language, "from")
				if errors.Is(errFrom, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return true
			}
		}

		if toType == "" {
			var errTo error
			toAddr, toLat, toLng, toCandidates, errTo = h.normalizeLocation(ctx, toText, currentLat, currentLng, hasLocation, true)
			if len(toCandidates) > 0 || errors.Is(errTo, errAmbiguousLocation) {
				state := &llm.PendingState{
					Action:       "call_taxi",
					Step:         "choose_location",
					CandidateFor: "to",
					Candidates:   toCandidates,
					Question:     buildCandidatesQuestionWithDistance(language, toCandidates, hasLocation, currentLat, currentLng),
					ToQuery:      toText,
					ToCandidates: toCandidates,
				}
				if fromType != "" {
					state.AddressTypeFrom = fromType
				} else {
					state.FromAddress = fromAddr
					state.FromLat = fromLat
					state.FromLng = fromLng
				}
				h.setConversationState(user.ID, state)
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    state.Question,
				})
				return true
			}
			if errTo != nil {
				msg := locationLookupFailedMessage(language, "to")
				if errors.Is(errTo, errOutsideServiceArea) {
					msg = outsideServiceMessage(language)
				}
				c.JSON(http.StatusOK, gin.H{
					"status":     "success",
					"request_id": requestID,
					"transcript": transcript,
					"action":     "ask_clarification",
					"message":    msg,
				})
				return true
			}
		}

		state := &llm.PendingState{
			Action:          "call_taxi",
			FromAddress:     fromAddr,
			FromLat:         fromLat,
			FromLng:         fromLng,
			ToAddress:       toAddr,
			ToLat:           toLat,
			ToLng:           toLng,
			AddressTypeFrom: fromType,
			AddressTypeTo:   toType,
		}
		if fromType != "" && !hasAddressTypeOrLabel(addresses, fromType) {
			state.Step = "ask_address_type"
			state.Question = updateAddressQuestion(language, fromType)
			state.MissingFields = []string{"from_address:" + fromType}
		} else if toType != "" && !hasAddressTypeOrLabel(addresses, toType) {
			state.Step = "ask_address_type"
			state.Question = updateAddressQuestion(language, toType)
			state.MissingFields = []string{"to_address:" + toType}
		} else if state.FromAddress == "" && state.AddressTypeFrom == "" {
			state.Step = "ask_pickup"
			state.Question = askPickupMessage(language)
			state.MissingFields = []string{"from_address"}
		} else if state.ToAddress == "" && state.AddressTypeTo == "" {
			state.Step = "ask_destination"
			state.Question = askDestinationMessage(language)
			state.MissingFields = []string{"to_address"}
		} else {
			state.Step = "confirm"
			state.Question = buildConfirmQuestion(state, addresses, language)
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
		return true
	}
	return false
}

func buildDebugLine(pending *llm.PendingState) string {
	if pending == nil {
		return "state=none"
	}
	parts := []string{}
	if pending.Action != "" {
		parts = append(parts, "action="+pending.Action)
	}
	if pending.Step != "" {
		parts = append(parts, "step="+pending.Step)
	}
	if pending.AddressTypeFrom != "" {
		parts = append(parts, "from_type="+pending.AddressTypeFrom)
	}
	if pending.FromAddress != "" {
		parts = append(parts, "from="+pending.FromAddress)
	}
	if pending.AddressTypeTo != "" {
		parts = append(parts, "to_type="+pending.AddressTypeTo)
	}
	if pending.ToAddress != "" {
		parts = append(parts, "to="+pending.ToAddress)
	}
	if pending.CustomLabel != "" {
		parts = append(parts, "label="+pending.CustomLabel)
	}
	if pending.CustomRole != "" {
		parts = append(parts, "role="+pending.CustomRole)
	}
	if pending.PlaceType != "" {
		parts = append(parts, "place="+pending.PlaceType)
	}
	if len(pending.MissingFields) > 0 {
		parts = append(parts, "missing="+strings.Join(pending.MissingFields, "|"))
	}
	if len(parts) == 0 {
		return "state=empty"
	}
	return strings.Join(parts, " ")
}

func buildDecisionDebug(decision llm.Decision) string {
	parts := []string{"llm_action=" + decision.Action}
	if decision.FromAddress != "" {
		parts = append(parts, "from="+decision.FromAddress)
	}
	if decision.ToAddress != "" {
		parts = append(parts, "to="+decision.ToAddress)
	}
	if decision.AddressTypeFrom != "" {
		parts = append(parts, "from_type="+decision.AddressTypeFrom)
	}
	if decision.AddressTypeTo != "" {
		parts = append(parts, "to_type="+decision.AddressTypeTo)
	}
	if len(decision.MissingFields) > 0 {
		parts = append(parts, "missing="+strings.Join(decision.MissingFields, "|"))
	}
	return strings.Join(parts, " ")
}

func resolveCustomRole(transcript string) string {
	text := normalizeText(transcript)
	if text == "" {
		return ""
	}
	if strings.Contains(text, "ելակետ") || strings.Contains(text, "որտեղից") || strings.Contains(text, "from") || strings.Contains(text, "տնից") || strings.Contains(text, "տանից") {
		return "from"
	}
	if strings.Contains(text, "gnalu") || strings.Contains(text, "gnal") || strings.Contains(text, "depi") || strings.Contains(text, "ur") || strings.Contains(text, "gnalu hasce") || strings.Contains(text, "gnalu hascen") {
		return "to"
	}
	if strings.Contains(text, "elaket") || strings.Contains(text, "vortexic") || strings.Contains(text, "vercnel") || strings.Contains(text, "vercnum") {
		return "from"
	}
	if strings.Contains(text, "գնալու") || strings.Contains(text, "դեպի") || strings.Contains(text, "ուր") || strings.Contains(text, "to") {
		return "to"
	}
	return ""
}

func isAnotherChoice(transcript string) bool {
	text := normalizeText(transcript)
	if text == "" {
		return false
	}
	anotherWords := []string{
		"մեկ այլ", "ուրիշ", "այլ", "մյուսը", "այլը",
		"another", "other", "next",
	}
	for _, word := range anotherWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func (h *Handler) normalizeLocation(ctx context.Context, input string, currentLat, currentLng float64, hasLocation bool, requireCandidates bool) (string, float64, float64, []llm.Candidate, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", 0, 0, nil, errors.New("empty location")
	}
	allowLooseMatch := looksLikePlusCode(trimmed) || looksLikeCoordinateInput(trimmed)
	normalizedWithDigits := replaceArmenianNumberWords(trimmed)
	cleanAddressOnly := stripTaxiWords(normalizedWithDigits)
	if strings.TrimSpace(cleanAddressOnly) == "" {
		cleanAddressOnly = trimmed
	}
	if h.maps == nil {
		return trimmed, 0, 0, nil, nil
	}
	queries := []string{}
	matchInputs := []string{cleanAddressOnly}
	landmarks := landmarkQueries(trimmed)
	allowLandmarkMatch := len(landmarks) > 0
	if allowLandmarkMatch {
		queries = appendUnique(queries, landmarks...)
	}
	chainQueries := chainSearchQueries(cleanAddressOnly)
	if len(chainQueries) > 0 {
		queries = appendUnique(queries, chainQueries...)
	}
	if containsArmenian(cleanAddressOnly) {
		llmTranslit := ""
		if h.llm != nil {
			if translated, err := h.llm.TransliterateAddress(ctx, cleanAddressOnly); err == nil {
				llmTranslit = strings.TrimSpace(translated)
			}
		}
		translit := transliterateArmenian(cleanAddressOnly)
		if llmTranslit != "" {
			matchInputs = appendUnique(matchInputs, llmTranslit)
		}
		if translit != "" && translit != llmTranslit {
			matchInputs = appendUnique(matchInputs, translit)
		}
		if stripped := stripGenitiveI(cleanAddressOnly, translit); stripped != "" && stripped != translit {
			matchInputs = appendUnique(matchInputs, stripped)
		}
		if llmTranslit != "" {
			queries = appendUnique(queries, expandTranslitQueries(cleanAddressOnly, llmTranslit)...)
		}
		if translit != "" && translit != llmTranslit {
			queries = appendUnique(queries, expandTranslitQueries(cleanAddressOnly, translit)...)
		}
	} else {
		queries = appendUnique(queries, expandTranslitQueries(cleanAddressOnly, cleanAddressOnly)...)
		translit := transliterateArmenian(cleanAddressOnly)
		if translit != trimmed {
			queries = appendUnique(queries, expandTranslitQueries(cleanAddressOnly, translit)...)
		}
		if translit != "" && translit != cleanAddressOnly {
			matchInputs = appendUnique(matchInputs, translit)
		}
	}
	proximity := ""
	if hasLocation {
		proximity = fmt.Sprintf("%f,%f", currentLat, currentLng)
	}
	tryLocal := func() (string, float64, float64, []llm.Candidate, error, bool) {
		candidates := localLocationCandidates(trimmed)
		if len(candidates) == 0 {
			return "", 0, 0, nil, nil, false
		}
		if len(candidates) == 1 {
			return candidates[0].Address, 0, 0, nil, nil, true
		}
		return "", 0, 0, candidates, errAmbiguousLocation, true
	}

	places, err := geocodeFirst(ctx, h.maps, queries, proximity, 20)
	if len(places) == 0 && len(chainQueries) > 0 {
		if poiPlaces, poiErr := searchPOIFirst(ctx, h.maps, chainQueries, proximity, 20); poiErr == nil && len(poiPlaces) > 0 {
			places = poiPlaces
			err = nil
		}
	}
	if isGenericYerevanResult(places, trimmed) {
		if isLocationVerbose() {
			log.Printf("loc: generic city result input=%q addr=%q name=%q", trimmed, places[0].Address, places[0].Name)
		}
		places = nil
	}
	if len(places) == 0 {
		if addr, lat, lng, candidates, localErr, ok := tryLocal(); ok {
			if isLocationVerbose() {
				log.Printf("loc: local fallback hit input=%q candidates=%d", trimmed, len(candidates))
			}
			return addr, lat, lng, candidates, localErr
		}
		if err != nil {
			return "", 0, 0, nil, err
		}
		if isLocationVerbose() {
			log.Printf("loc: no matches input=%q (google/local empty)", trimmed)
		}
		return "", 0, 0, nil, errors.New("location not found")
	}
	if !allowLooseMatch {
		filtered := filterPlacesByQuery(matchInputs, places)
		if len(filtered) > 0 {
			places = filtered
		} else if len(places) == 1 {
			// Keep single result even if token matching failed (brand queries often resolve to street-only addresses).
			if isLocationVerbose() {
				log.Printf("loc: keep single google result input=%q addr=%q", trimmed, places[0].Address)
			}
		} else if !allowLandmarkMatch {
			if addr, lat, lng, candidates, localErr, ok := tryLocal(); ok {
				if isLocationVerbose() {
					log.Printf("loc: local fallback after filter miss input=%q candidates=%d", trimmed, len(candidates))
				}
				return addr, lat, lng, candidates, localErr
			}
			if isLocationVerbose() {
				log.Printf("loc: filtered miss input=%q google_results=%d", trimmed, len(places))
			}
			return "", 0, 0, nil, errors.New("location not found")
		}
	}
	candidates := make([]llm.Candidate, 0, len(places))
	for _, place := range places {
		candidates = append(candidates, llm.Candidate{
			Label:     place.Name,
			Address:   place.Address,
			Latitude:  place.Latitude,
			Longitude: place.Longitude,
		})
	}
	if len(candidates) > 1 {
		return "", 0, 0, candidates, errAmbiguousLocation
	}
	return candidates[0].Address, candidates[0].Latitude, candidates[0].Longitude, nil, nil
}

func geocodeFirst(ctx context.Context, client maps.Client, queries []string, proximity string, limit int) ([]maps.Place, error) {
	var lastErr error
	for _, query := range queries {
		if strings.TrimSpace(query) == "" {
			continue
		}
		results, err := client.Geocode(ctx, query)
		if err == nil && len(results) > 0 {
			filtered := filterPlacesToYerevan(results)
			if len(filtered) > 0 {
				if limit > 0 && len(filtered) > limit {
					filtered = filtered[:limit]
				}
				return filtered, nil
			}
			lastErr = errOutsideServiceArea
		}
		if err != nil {
			lastErr = err
		}
		if proximity != "" {
			if places, err := client.SearchPOI(ctx, query, proximity, limit); err == nil && len(places) > 0 {
				filtered := filterPlacesToYerevan(places)
				if len(filtered) > 0 {
					return filtered, nil
				}
				lastErr = errOutsideServiceArea
			} else if err != nil {
				lastErr = err
			}
		}
	}
	return nil, lastErr
}

func searchPOIFirst(ctx context.Context, client maps.Client, queries []string, proximity string, limit int) ([]maps.Place, error) {
	var lastErr error
	for _, query := range queries {
		if strings.TrimSpace(query) == "" {
			continue
		}
		results, err := client.SearchPOI(ctx, query, proximity, limit)
		if err == nil && len(results) > 0 {
			filtered := filterPlacesToYerevan(results)
			if len(filtered) > 0 {
				if limit > 0 && len(filtered) > limit {
					filtered = filtered[:limit]
				}
				return filtered, nil
			}
			lastErr = errOutsideServiceArea
		}
		if err != nil {
			lastErr = err
		}
	}
	return nil, lastErr
}

func transliterateArmenian(input string) string {
	text := strings.TrimSpace(input)
	if text == "" {
		return input
	}
	text = strings.ReplaceAll(text, "Ու", "U")
	text = strings.ReplaceAll(text, "ու", "u")
	mapper := map[rune]string{
		'ա': "a", 'բ': "b", 'գ': "g", 'դ': "d", 'ե': "e", 'զ': "z", 'է': "e", 'ը': "y",
		'թ': "t", 'ժ': "zh", 'ի': "i", 'լ': "l", 'խ': "kh", 'ծ': "ts", 'կ': "k", 'հ': "h",
		'ձ': "dz", 'ղ': "gh", 'ճ': "ch", 'մ': "m", 'յ': "y", 'ն': "n", 'շ': "sh", 'ո': "o",
		'չ': "ch", 'պ': "p", 'ջ': "j", 'ռ': "r", 'ս': "s", 'վ': "v", 'տ': "t", 'ր': "r",
		'ց': "ts", 'փ': "p", 'ք': "q", 'օ': "o", 'ֆ': "f",
		'Ա': "A", 'Բ': "B", 'Գ': "G", 'Դ': "D", 'Ե': "E", 'Զ': "Z", 'Է': "E", 'Ը': "Y",
		'Թ': "T", 'Ժ': "Zh", 'Ի': "I", 'Լ': "L", 'Խ': "Kh", 'Ծ': "Ts", 'Կ': "K", 'Հ': "H",
		'Ձ': "Dz", 'Ղ': "Gh", 'Ճ': "Ch", 'Մ': "M", 'Յ': "Y", 'Ն': "N", 'Շ': "Sh", 'Ո': "O",
		'Չ': "Ch", 'Պ': "P", 'Ջ': "J", 'Ռ': "R", 'Ս': "S", 'Վ': "V", 'Տ': "T", 'Ր': "R",
		'Ց': "Ts", 'Փ': "P", 'Ք': "Q", 'Օ': "O", 'Ֆ': "F",
	}
	var b strings.Builder
	for _, r := range text {
		if val, ok := mapper[r]; ok {
			b.WriteString(val)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func replaceArmenianNumberWords(input string) string {
	if strings.TrimSpace(input) == "" {
		return input
	}
	numberMap := map[string]string{
		"զրո":   "0",
		"մեկ":   "1",
		"երկու": "2",
		"երեք":  "3",
		"չորս":  "4",
		"հինգ":  "5",
		"վեց":   "6",
		"յոթ":   "7",
		"ութ":   "8",
		"ինը":   "9",
		"տաս":   "10", "տասը": "10",
		"տասնմեկ":   "11",
		"տասներկու": "12",
		"տասներեք":  "13",
		"տասնչորս":  "14",
		"տասնհինգ":  "15",
		"տասնվեց":   "16",
		"տասնյոթ":   "17",
		"տասնութ":   "18",
		"տասնինը":   "19",
		"քսան":      "20",
		"քսանմեկ":   "21", "քսան մեկ": "21",
		"քսաներկու": "22", "քսան երկու": "22",
		"քսաներեք": "23", "քսան երեք": "23",
		"քսանչորս": "24", "քսան չորս": "24",
		"քսանհինգ": "25", "քսան հինգ": "25",
		"քսանվեց": "26", "քսան վեց": "26",
		"քսանյոթ": "27", "քսան յոթ": "27",
		"քսանութ": "28", "քսան ութ": "28",
		"քսանինը": "29", "քսան ինը": "29",
		"երեսուն":    "30",
		"քառասուն":   "40",
		"հիսուն":     "50",
		"վաթսուն":    "60",
		"յոթանասուն": "70",
		"ութսուն":    "80",
		"իննսուն":    "90",
	}

	tokens := strings.Fields(input)
	changed := false
	for i, tok := range tokens {
		lower := strings.ToLower(tok)
		if replacement, ok := numberMap[lower]; ok {
			tokens[i] = replacement
			changed = true
		}
	}
	if changed {
		return strings.Join(tokens, " ")
	}

	lowerInput := strings.ToLower(strings.TrimSpace(input))
	if replacement, ok := numberMap[lowerInput]; ok {
		return replacement
	}
	return input
}

var taxiWordIgnore = map[string]struct{}{
	"տաքսի": {}, "կանչիր": {}, "կանչի": {}, "կանչել": {}, "կանչեք": {}, "կանչ": {},
	"գնանք": {}, "գնա": {}, "գնալ": {}, "գնալու": {}, "գնացող": {},
	"երթանք": {}, "երթալ": {}, "երթա": {}, "երթալու": {},
	"taxi": {}, "taksi": {},
	"kanchi": {}, "kanchir": {}, "kanch": {},
	"gnum": {}, "gnam": {}, "gnal": {}, "gnalu": {}, "gnumem": {}, "gnem": {}, "gnatsink": {},
	"gnum-enq": {}, "gnatsel": {}, "gnalu em": {},
	"depi": {}, "toward": {}, "towards": {}, "ur": {}, "elin": {}, "elinum": {}, "em": {}, "եմ": {},
	"գնամ": {}, "գնում": {}, "գնես": {}, "գնացի": {}, "գնաց": {}, "գնացինք": {},
	"call": {}, "please": {}, "pls": {}, "plz": {}, "lets": {}, "let's": {}, "let": {},
	"go": {}, "going": {}, "take": {}, "ride": {}, "order": {}, "book": {}, "need": {}, "want": {},
}

func stripTaxiWords(input string) string {
	if strings.TrimSpace(input) == "" {
		return input
	}
	tokens := strings.Fields(input)
	filtered := tokens[:0]
	for _, tok := range tokens {
		if _, skip := taxiWordIgnore[normalizeText(tok)]; skip {
			continue
		}
		filtered = append(filtered, tok)
	}
	if len(filtered) == 0 {
		return strings.TrimSpace(input)
	}
	cleaned := strings.Join(filtered, " ")
	return stripLeadingTaxiPhrase(cleaned)
}

func hasMeaningfulRouteTokens(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, tok := range strings.Fields(text) {
		normalized := normalizeText(tok)
		if normalized == "" {
			continue
		}
		if isFromMarker(normalized) || isToMarker(normalized) {
			continue
		}
		if _, skip := taxiWordIgnore[normalized]; skip {
			continue
		}
		return true
	}
	return false
}

func stripLeadingTaxiPhrase(text string) string {
	phrases := []string{
		"gnum em", "gnumenq", "gnum-enq", "gnumenq", "gnum", "gnem",
		"gnalu em", "gnal em", "gnam", "gnumem",
		"taksi", "taxi", "kanchi", "kanchir", "kanch",
		"գնամ", "գնում եմ", "գնու՞մ եմ", "գնու՞մ", "գնա", "գնանք",
	}
	clean := strings.ToLower(strings.TrimSpace(text))
	for {
		trimmed := false
		for _, phrase := range phrases {
			if strings.HasPrefix(clean, phrase) {
				text = strings.TrimSpace(text[len(phrase):])
				clean = strings.ToLower(text)
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	return text
}

func isTaxiIntent(transcript string) bool {
	text := strings.ToLower(strings.TrimSpace(transcript))
	if text == "" {
		return false
	}
	keywords := []string{
		"տաքսի", "կանչ", "տաքսի կանչ", "մեքենա", "տաքսի տուն", "տուն",
		"taksi", "taxi", "taqsi", "taqsi kanch", "taqsi kanchi", "taqsi kanchir", "kanch", "kanchir", "kanchi", "tun",
		"գնամ", "գնանք", "գնալ", "գնալու", "գնա", "գնում եմ", "գնում ենք", "գնու՞մ",
		"երթամ", "երթանք", "երթալ", "երթալու", "երթա",
		"gnam", "gnal", "gnalu", "gnum", "gnum em", "gnumenq", "gnatsink",
		"ertam", "ertank", "ertal", "ertalu",
	}
	for _, word := range keywords {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func missingFieldsForDecision(decision llm.Decision, from, to string) []string {
	fields := []string{}
	if from == "" {
		if decision.AddressTypeFrom != "" {
			fields = append(fields, "from_address:"+strings.ToLower(decision.AddressTypeFrom))
		} else {
			fields = append(fields, "from_address")
		}
	}
	if to == "" {
		if decision.AddressTypeTo != "" {
			fields = append(fields, "to_address:"+strings.ToLower(decision.AddressTypeTo))
		} else {
			fields = append(fields, "to_address")
		}
	}
	return fields
}

func missingAddressMessage(lang, addressType, direction string) string {
	if addressType != "" {
		if strings.HasPrefix(strings.ToLower(addressType), "label:") {
			label := strings.TrimPrefix(addressType, "label:")
			return askAddressLabelMessage(lang, label)
		}
		return updateAddressQuestion(lang, addressType)
	}
	if direction == "from" {
		return askPickupMessage(lang)
	}
	return askDestinationMessage(lang)
}

func addressTypeLabel(lang, addressType string) string {
	switch strings.ToLower(strings.TrimSpace(addressType)) {
	case "home":
		switch strings.ToLower(strings.TrimSpace(lang)) {
		case "ru":
			return "дома"
		case "en":
			return "home"
		default:
			return "տան"
		}
	case "work":
		switch strings.ToLower(strings.TrimSpace(lang)) {
		case "ru":
			return "работы"
		case "en":
			return "work"
		default:
			return "աշխատանքի"
		}
	case "gym":
		switch strings.ToLower(strings.TrimSpace(lang)) {
		case "ru":
			return "спортзала"
		case "en":
			return "gym"
		default:
			return "մարզասրահի"
		}
	default:
		if strings.ToLower(strings.TrimSpace(lang)) == "hy" {
			return armenianAddressType(addressType)
		}
		return strings.TrimSpace(addressType)
	}
}

func updateAddressQuestion(lang, addressType string) string {
	label := addressTypeLabel(lang, addressType)
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		if label == "" {
			return "Пожалуйста, укажите адрес."
		}
		return fmt.Sprintf("Пожалуйста, укажите адрес %s.", label)
	case "en":
		if label == "" {
			return "Please provide the address."
		}
		return fmt.Sprintf("Please provide your %s address.", label)
	default:
		if label == "" {
			return "Խնդրում եմ ասեք հասցեն։"
		}
		return fmt.Sprintf("Խնդրում եմ ասեք %s հասցեն։", label)
	}
}

func capitalizeASCII(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

func updatedAddressMessage(lang, addressType string) string {
	label := addressTypeLabel(lang, addressType)
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		if label == "" {
			return "Адрес обновлён."
		}
		return fmt.Sprintf("Адрес %s обновлён.", label)
	case "en":
		if label == "" {
			return "Address updated."
		}
		return fmt.Sprintf("%s address updated.", capitalizeASCII(label))
	default:
		if label == "" {
			return "Հասցեն թարմացրեցի։"
		}
		return fmt.Sprintf("%s հասցեն թարմացրեցի։", label)
	}
}

func armenianAddressType(addressType string) string {
	switch strings.ToLower(addressType) {
	case "home":
		return "տան"
	case "work":
		return "աշխատանքի"
	case "gym":
		return "մարզասրահի"
	default:
		return "հասցեն"
	}
}

func (h *Handler) applyPendingAnswer(userID string, pending *llm.PendingState, transcript, currentAddr string, currentLat, currentLng float64, hasLocation bool, language string, requireCandidates bool) (string, string, *llm.PendingState, error) {
	clean := strings.TrimSpace(transcript)
	if clean == "" {
		return "", "", nil, errors.New("empty answer")
	}
	if isQuestionLike(clean) {
		return "", "", nil, errors.New("not an address answer")
	}
	if strings.EqualFold(pending.FromAddress, clean) || strings.EqualFold(pending.ToAddress, clean) {
		if strings.EqualFold(pending.FromAddress, clean) {
			pending.FromAddress = ""
		}
		if strings.EqualFold(pending.ToAddress, clean) {
			pending.ToAddress = ""
		}
	}
	homeMention := detectHomeIntent(clean) != ""

	addresses, err := h.listAddresses(userID)
	if err != nil {
		return "", "", nil, err
	}

	handledCurrentLocation := false
	if isCurrentLocationOnly(clean) && hasLocation {
		addr := strings.TrimSpace(currentAddr)
		if addr == "" {
			addr = fmt.Sprintf("%f,%f", currentLat, currentLng)
		}
		if hasMissingField(pending.MissingFields, "from_address") {
			pending.FromAddress = addr
			pending.FromLat = currentLat
			pending.FromLng = currentLng
			pending.AddressTypeFrom = ""
			handledCurrentLocation = true
		} else if hasMissingField(pending.MissingFields, "to_address") {
			pending.ToAddress = addr
			pending.ToLat = currentLat
			pending.ToLng = currentLng
			pending.AddressTypeTo = ""
			handledCurrentLocation = true
		}
	}
	if !handledCurrentLocation {
		for _, field := range pending.MissingFields {
			if strings.Contains(clean, ",") {
				clean = strings.TrimSuffix(clean, ",")
				clean = strings.TrimSpace(clean)
			}
			parts := strings.SplitN(field, ":", 2)
			base := parts[0]
			addressType := ""
			if len(parts) == 2 {
				addressType = parts[1]
			}

			switch base {
			case "from_address":
				if addressType != "" {
					if addressType == "home" && !homeMention {
						addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
						pending.FromAddress = addr
						pending.FromLat = lat
						pending.FromLng = lng
						pending.AddressTypeFrom = ""
					} else {
						addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
						_ = h.saveAddress(userID, llm.SaveAddress{
							Type:      addressType,
							Label:     addressType,
							Address:   addr,
							Latitude:  lat,
							Longitude: lng,
						})
						pending.AddressTypeFrom = addressType
						pending.FromAddress = ""
					}
				} else {
					addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
					pending.FromAddress = addr
					pending.FromLat = lat
					pending.FromLng = lng
				}
			case "to_address":
				if addressType != "" {
					if addressType == "home" && !homeMention {
						addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
						pending.ToAddress = addr
						pending.ToLat = lat
						pending.ToLng = lng
						pending.AddressTypeTo = ""
					} else {
						addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
						_ = h.saveAddress(userID, llm.SaveAddress{
							Type:      addressType,
							Label:     addressType,
							Address:   addr,
							Latitude:  lat,
							Longitude: lng,
						})
						pending.AddressTypeTo = addressType
						pending.ToAddress = ""
					}
				} else {
					addr, lat, lng, _, _ := h.normalizeLocation(context.Background(), clean, currentLat, currentLng, hasLocation, requireCandidates)
					pending.ToAddress = addr
					pending.ToLat = lat
					pending.ToLng = lng
				}
			}
		}
	}

	addresses, err = h.listAddresses(userID)
	if err != nil {
		return "", "", nil, err
	}
	decision := llm.Decision{
		Action:          "call_taxi",
		FromAddress:     pending.FromAddress,
		ToAddress:       pending.ToAddress,
		AddressTypeFrom: pending.AddressTypeFrom,
		AddressTypeTo:   pending.AddressTypeTo,
	}
	fromAddress, toAddress, missingFields, err := h.resolveAddresses(addresses, decision, language)
	if err != nil && len(missingFields) == 0 {
		return "", "", nil, err
	}
	if len(missingFields) > 0 {
		state := &llm.PendingState{
			Question:        missingAddressMessage(language, decision.AddressTypeTo, "to"),
			MissingFields:   missingFields,
			Action:          "call_taxi",
			FromAddress:     decision.FromAddress,
			ToAddress:       decision.ToAddress,
			AddressTypeFrom: decision.AddressTypeFrom,
			AddressTypeTo:   decision.AddressTypeTo,
		}
		if len(missingFields) > 0 {
			if strings.HasPrefix(missingFields[0], "from_address") {
				state.Question = missingAddressMessage(language, decision.AddressTypeFrom, "from")
			}
		}
		return "", "", state, nil
	}
	return fromAddress, toAddress, nil, nil
}

func hasMissingField(missing []string, prefix string) bool {
	for _, field := range missing {
		if strings.HasPrefix(field, prefix) {
			return true
		}
	}
	return false
}

func generateTestPhone() string {
	value := time.Now().UnixNano() % 1000000000
	return fmt.Sprintf("+374%09d", value)
}

func buildConfirmQuestion(pending *llm.PendingState, addresses []models.Address, lang string) string {
	decision := llm.Decision{
		Action:          "call_taxi",
		FromAddress:     pending.FromAddress,
		ToAddress:       pending.ToAddress,
		AddressTypeFrom: pending.AddressTypeFrom,
		AddressTypeTo:   pending.AddressTypeTo,
	}
	fromAddr, toAddr, _, err := resolveAddressesStatic(addresses, decision, lang)
	if err != nil {
		return confirmTaxiOrderMessage(lang)
	}
	return confirmTaxiMessage(lang, fromAddr, toAddr)
}

func resolveAddressesStatic(addresses []models.Address, decision llm.Decision, lang string) (string, string, []string, error) {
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
	return from, to, nil, nil
}

func mapAddressContext(addresses []models.Address) []llm.AddressContext {
	result := make([]llm.AddressContext, 0, len(addresses))
	for _, address := range addresses {
		result = append(result, llm.AddressContext{
			Type:      address.Type,
			Label:     address.Label,
			Address:   address.Address,
			IsDefault: address.IsDefault,
		})
	}
	return result
}

type chatSession struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"created_at"`
}

func (h *Handler) currentSessionKey(userID string) string {
	return fmt.Sprintf("chat:session:%s:current", userID)
}

func (h *Handler) sessionListKey(userID string) string {
	return fmt.Sprintf("chat:session:%s:list", userID)
}

func (h *Handler) historyKey(userID, sessionID string) string {
	return fmt.Sprintf("chat:%s:%s", userID, sessionID)
}

func (h *Handler) conversationKey(userID, sessionID string) string {
	return fmt.Sprintf("conv:%s:%s", userID, sessionID)
}

func (h *Handler) getCurrentSessionID(userID string) (string, bool) {
	key := h.currentSessionKey(userID)
	value, err := h.redis.Get(context.Background(), key).Result()
	if err != nil || strings.TrimSpace(value) == "" {
		return "", false
	}
	return strings.TrimSpace(value), true
}

func (h *Handler) ensureSessionID(userID string) string {
	if sessionID, ok := h.getCurrentSessionID(userID); ok {
		return sessionID
	}
	return h.startNewSession(userID)
}

func (h *Handler) startNewSession(userID string) string {
	sessionID := ids.New()
	ctx := context.Background()
	h.redis.Set(ctx, h.currentSessionKey(userID), sessionID, 0)
	record := chatSession{
		ID:        sessionID,
		CreatedAt: time.Now().Unix(),
	}
	raw, _ := json.Marshal(record)
	h.redis.RPush(ctx, h.sessionListKey(userID), raw)
	return sessionID
}

func (h *Handler) appendHistory(userID string, msgs []llm.Message) {
	if len(msgs) == 0 {
		return
	}
	sessionID := h.ensureSessionID(userID)
	key := h.historyKey(userID, sessionID)
	ctx := context.Background()
	for _, msg := range msgs {
		raw, _ := json.Marshal(msg)
		h.redis.RPush(ctx, key, raw)
	}
	h.redis.LTrim(ctx, key, -20, -1)
}

func (h *Handler) clearChatHistory(userID string) {
	sessionID, ok := h.getCurrentSessionID(userID)
	if !ok {
		return
	}
	key := h.historyKey(userID, sessionID)
	h.redis.Del(context.Background(), key)
}

type xosumJob struct {
	UserID    string  `json:"user_id"`
	Phone     string  `json:"phone"`
	RequestID string  `json:"request_id"`
	DocID     string  `json:"doc_id"`
	Lat       float64 `json:"lat"`
	Lng       float64 `json:"lng"`
	HasLoc    bool    `json:"has_loc"`
	CreatedAt int64   `json:"created_at"`
}

func (h *Handler) storeXosumJob(userID, phone, requestID, docID string, location RequestLocation) {
	job := xosumJob{
		UserID:    userID,
		Phone:     phone,
		RequestID: requestID,
		DocID:     docID,
		CreatedAt: time.Now().Unix(),
	}
	if location.Provided {
		job.Lat = location.Lat
		job.Lng = location.Lng
		job.HasLoc = true
	}
	data, _ := json.Marshal(job)
	key := fmt.Sprintf("xosum:job:%s", docID)
	h.redis.Set(context.Background(), key, data, time.Hour)
}

func (h *Handler) getXosumJob(docID string) (xosumJob, bool) {
	key := fmt.Sprintf("xosum:job:%s", docID)
	raw, err := h.redis.Get(context.Background(), key).Result()
	if err != nil {
		return xosumJob{}, false
	}
	var job xosumJob
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return xosumJob{}, false
	}
	return job, true
}

func (h *Handler) storeXosumTranscript(docID, transcript string) {
	key := fmt.Sprintf("xosum:transcript:%s", docID)
	h.redis.Set(context.Background(), key, transcript, time.Hour)
}

func (h *Handler) getXosumTranscript(docID string) (string, bool) {
	key := fmt.Sprintf("xosum:transcript:%s", docID)
	value, err := h.redis.Get(context.Background(), key).Result()
	if err != nil || strings.TrimSpace(value) == "" {
		return "", false
	}
	return value, true
}

func (h *Handler) setDebug(userID, debug string) {
	key := fmt.Sprintf("debug:%s", userID)
	h.redis.Set(context.Background(), key, debug, h.cfg.ConversationTTL)
}

func (h *Handler) getDebug(userID string) string {
	key := fmt.Sprintf("debug:%s", userID)
	value, err := h.redis.Get(context.Background(), key).Result()
	if err != nil {
		return ""
	}
	return value
}

func parseLocationFromForm(c *gin.Context) RequestLocation {
	latStr := strings.TrimSpace(c.PostForm("lat"))
	lngStr := strings.TrimSpace(c.PostForm("lng"))
	if latStr == "" {
		latStr = strings.TrimSpace(c.GetHeader("X-User-Lat"))
	}
	if lngStr == "" {
		lngStr = strings.TrimSpace(c.GetHeader("X-User-Lng"))
	}
	if latStr == "" || lngStr == "" {
		return RequestLocation{}
	}
	lat, err1 := strconv.ParseFloat(latStr, 64)
	lng, err2 := strconv.ParseFloat(lngStr, 64)
	if err1 != nil || err2 != nil {
		return RequestLocation{}
	}
	return RequestLocation{Lat: lat, Lng: lng, Provided: true}
}

func (h *Handler) getHistory(userID string) []llm.Message {
	sessionID := h.ensureSessionID(userID)
	key := h.historyKey(userID, sessionID)
	ctx := context.Background()
	values, err := h.redis.LRange(ctx, key, 0, -1).Result()
	if err != nil {
		return nil
	}
	result := make([]llm.Message, 0, len(values))
	for _, raw := range values {
		var msg llm.Message
		if err := json.Unmarshal([]byte(raw), &msg); err == nil {
			result = append(result, msg)
		}
	}
	return result
}

func (h *Handler) getConversationState(userID string) (*llm.PendingState, error) {
	sessionID, ok := h.getCurrentSessionID(userID)
	if !ok {
		return nil, nil
	}
	key := h.conversationKey(userID, sessionID)
	data, err := h.redis.Get(context.Background(), key).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, nil
		}
		return nil, err
	}
	var state llm.PendingState
	if err := json.Unmarshal([]byte(data), &state); err != nil {
		return nil, err
	}
	return &state, nil
}

func (h *Handler) setConversationState(userID string, state *llm.PendingState) {
	sessionID := h.ensureSessionID(userID)
	key := h.conversationKey(userID, sessionID)
	data, _ := json.Marshal(state)
	h.redis.Set(context.Background(), key, data, h.cfg.ConversationTTL)
}

func (h *Handler) clearConversationState(userID string) {
	sessionID, ok := h.getCurrentSessionID(userID)
	if !ok {
		return
	}
	key := h.conversationKey(userID, sessionID)
	h.redis.Del(context.Background(), key)
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-User-Phone, X-Auth-Timestamp, X-Auth-Nonce, X-Auth-Signature")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	}
}

func parseProximity(value string) (float64, float64) {
	parts := strings.Split(strings.TrimSpace(value), ",")
	if len(parts) != 2 {
		return 0, 0
	}
	lng, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	lat, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return lat, lng
}

const currentLocationToken = "__current_location__"

func extractFromTo(transcript string) (string, string) {
	segments := splitTranscriptSegments(transcript)
	var bestFrom, bestTo string
	for _, segment := range segments {
		fromText, toText := extractFromToSegment(segment)
		if fromText != "" && toText != "" {
			bestFrom = fromText
			bestTo = toText
		}
	}
	if bestFrom != "" && bestTo != "" {
		return bestFrom, bestTo
	}
	return extractFromToSegment(transcript)
}

func extractFromToWithLanguage(transcript, language string) (string, string) {
	segments := splitTranscriptSegments(transcript)
	bestScore := -1
	bestFrom := ""
	bestTo := ""
	for _, segment := range segments {
		fromText, toText := extractFromToSegment(segment)
		if fromText == "" || toText == "" {
			continue
		}
		score := len([]rune(fromText)) + len([]rune(toText))
		switch strings.ToLower(strings.TrimSpace(language)) {
		case "hy":
			if containsArmenian(segment) {
				score += 10
			}
		case "ru":
			if containsCyrillic(segment) {
				score += 10
			}
		case "en":
			if containsLatin(segment) && !containsArmenian(segment) && !containsCyrillic(segment) {
				score += 10
			}
		}
		if score > bestScore {
			bestScore = score
			bestFrom = fromText
			bestTo = toText
		}
	}
	if bestScore >= 0 {
		return bestFrom, bestTo
	}
	return extractFromTo(transcript)
}

func splitTranscriptSegments(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '.', '!', '?', ';', '\n', '։':
			return true
		default:
			return false
		}
	})
}

func extractFromToSegment(segment string) (string, string) {
	origTokens := strings.Fields(segment)
	if len(origTokens) == 0 {
		return "", ""
	}
	tokens := make([]string, 0, len(origTokens))
	for _, t := range origTokens {
		tokens = append(tokens, strings.TrimSpace(t))
	}
	var fromParts, toParts []string
	state := ""
	firstToIndex := -1
	fromSuffixIndex := -1
	sawToMarker := false
	for i, tok := range tokens {
		lower := strings.ToLower(strings.Trim(tok, ".,:;!?"))
		switch {
		case isFromMarker(lower):
			state = "from"
			continue
		case isToMarker(lower):
			if firstToIndex == -1 {
				firstToIndex = i
			}
			sawToMarker = true
			state = "to"
			continue
		case state == "" && strings.HasSuffix(lower, "ից"):
			state = "from"
		}
		if state == "from" && strings.HasSuffix(lower, "ից") {
			fromSuffixIndex = i
		}
		if state == "from" {
			fromParts = append(fromParts, tok)
		} else if state == "to" {
			toParts = append(toParts, tok)
		}
	}
	if !sawToMarker && len(toParts) == 0 && fromSuffixIndex >= 0 && fromSuffixIndex < len(tokens)-1 {
		candidateFromTokens := make([]string, 0, fromSuffixIndex+1)
		for _, tok := range tokens[:fromSuffixIndex+1] {
			lower := strings.ToLower(strings.Trim(tok, ".,:;!?"))
			if isFromMarker(lower) || isToMarker(lower) {
				continue
			}
			candidateFromTokens = append(candidateFromTokens, tok)
		}
		candidateToTokens := make([]string, 0, len(tokens)-(fromSuffixIndex+1))
		for _, tok := range tokens[fromSuffixIndex+1:] {
			lower := strings.ToLower(strings.Trim(tok, ".,:;!?"))
			if isFromMarker(lower) || isToMarker(lower) {
				continue
			}
			candidateToTokens = append(candidateToTokens, tok)
		}
		fromCandidateText := strings.TrimSpace(strings.Join(candidateFromTokens, " "))
		toCandidateText := strings.TrimSpace(strings.Join(candidateToTokens, " "))
		if hasMeaningfulRouteTokens(fromCandidateText) && hasMeaningfulRouteTokens(toCandidateText) {
			fromParts = candidateFromTokens
			toParts = candidateToTokens
		}
	}
	if len(fromParts) == 0 && len(toParts) > 0 && firstToIndex > 0 {
		candidateTokens := make([]string, 0, firstToIndex)
		for _, tok := range tokens[:firstToIndex] {
			lower := strings.ToLower(strings.Trim(tok, ".,:;!?"))
			if isFromMarker(lower) || isToMarker(lower) {
				continue
			}
			candidateTokens = append(candidateTokens, tok)
		}
		candidateText := strings.TrimSpace(strings.Join(candidateTokens, " "))
		if candidateText != "" && hasMeaningfulRouteTokens(candidateText) {
			fromParts = candidateTokens
		}
	}
	fromTextRaw := strings.TrimSpace(strings.Join(fromParts, " "))
	toTextRaw := strings.TrimSpace(strings.Join(toParts, " "))
	if hasCurrent, remainder := stripCurrentLocationPhrase(fromTextRaw); hasCurrent {
		fromTextRaw = currentLocationToken
		if strings.TrimSpace(toTextRaw) == "" && strings.TrimSpace(remainder) != "" {
			toTextRaw = remainder
		}
	}
	fromText := fromTextRaw
	if fromTextRaw != currentLocationToken {
		fromText = cleanRouteText(fromTextRaw)
	}
	toText := cleanRouteText(toTextRaw)
	return fromText, toText
}

func cleanRouteText(text string) string {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return ""
	}
	cleaned = stripTaxiWords(cleaned)
	cleaned = stripLeadingTaxiPhrase(cleaned)
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.Trim(cleaned, ".,:;!?")
	cleaned = strings.TrimSpace(stripArmenianAblativeSuffix(cleaned))
	return cleaned
}

func stripArmenianAblativeSuffix(text string) string {
	tokens := strings.Fields(text)
	if len(tokens) == 0 {
		return text
	}
	for i, tok := range tokens {
		trimmed := strings.Trim(tok, ".,:;!?")
		if len([]rune(trimmed)) <= 3 {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == "տնից" {
			tokens[i] = "տուն"
			continue
		}
		if strings.HasSuffix(lower, "յից") {
			tokens[i] = strings.TrimSuffix(trimmed, "յից")
			continue
		}
		if strings.HasSuffix(lower, "ից") {
			tokens[i] = strings.TrimSuffix(trimmed, "ից")
		}
	}
	return strings.Join(tokens, " ")
}

func stripCurrentLocationPhrase(text string) (bool, string) {
	normalized := normalizeText(text)
	if normalized == "" {
		return false, ""
	}
	found := false
	phrases := []string{
		"from my location",
		"from current location",
		"from here",
		"my current location",
		"current location",
		"my location",
		"my position",
		"my coordinates",
		"моё местоположение",
		"мое местоположение",
		"текущее местоположение",
		"от моего местоположения",
		"мою локацию",
		"моя локация",
		"իմ գտնվելու վայրից",
		"իմ գտնվելու վայր",
		"իմ տեղից",
		"իմ տեղ",
		"իմ դիրքից",
		"իմ դիրքը",
	}
	for _, phrase := range phrases {
		if strings.Contains(normalized, phrase) {
			normalized = strings.ReplaceAll(normalized, phrase, " ")
			found = true
		}
	}
	tokens := strings.Fields(normalized)
	filtered := tokens[:0]
	singleTokens := map[string]struct{}{
		"here":     {},
		"there":    {},
		"отсюда":   {},
		"тут":      {},
		"сюда":     {},
		"այստեղ":   {},
		"այստեղից": {},
		"տեղից":    {},
		"տեղում":   {},
	}
	for _, tok := range tokens {
		if _, ok := singleTokens[tok]; ok {
			found = true
			continue
		}
		filtered = append(filtered, tok)
	}
	normalized = strings.Join(filtered, " ")
	normalized = stripLeadingRouteConnectors(normalized)
	if !found {
		return false, ""
	}
	return true, normalized
}

func stripLeadingRouteConnectors(text string) string {
	tokens := strings.Fields(text)
	if len(tokens) == 0 {
		return text
	}
	connectors := map[string]struct{}{
		"from":   {},
		"to":     {},
		"of":     {},
		"in":     {},
		"depi":   {},
		"դեպի":   {},
		"մինչև":  {},
		"մինչեւ": {},
		"до":     {},
		"к":      {},
		"в":      {},
		"на":     {},
	}
	start := 0
	for start < len(tokens) {
		if _, ok := connectors[tokens[start]]; ok {
			start++
			continue
		}
		break
	}
	return strings.Join(tokens[start:], " ")
}

func isCurrentLocationOnly(text string) bool {
	found, remainder := stripCurrentLocationPhrase(text)
	return found && strings.TrimSpace(remainder) == ""
}

func isFromMarker(tok string) bool {
	markers := []string{"от", "ից", "ic", "from"}
	for _, m := range markers {
		if tok == m {
			return true
		}
	}
	return false
}

func isToMarker(tok string) bool {
	markers := []string{"до", "մինչև", "մինչեւ", "minchev", "to", "դեպի", "depi"}
	for _, m := range markers {
		if tok == m {
			return true
		}
	}
	return false
}

package ibapi

import (
	"encoding/binary"
	"testing"

	"github.com/scmhub/ibapi/protobuf"
)

// Self-contained tests for the TWS API 1051.01-1053.01 sync (no TWS/Gateway needed).

func TestApiSyncMaxClientVersion(t *testing.T) {
	if MAX_CLIENT_VER != UNIFIED_VERSION_EARLY_SESSION || UNIFIED_VERSION_EARLY_SESSION != 228 {
		t.Fatalf("MAX_CLIENT_VER = %d, want UNIFIED_VERSION_EARLY_SESSION (228)", MAX_CLIENT_VER)
	}
	if UNIFIED_VERSION_COMBO_IMPLIED_BID_ASK != 227 {
		t.Fatalf("UNIFIED_VERSION_COMBO_IMPLIED_BID_ASK = %d, want 227", UNIFIED_VERSION_COMBO_IMPLIED_BID_ASK)
	}
}

func TestApiSyncComboImpliedTickTypes(t *testing.T) {
	// IDs must match the official clients (C++ EWrapper.h, Java TickType.java).
	cases := []struct {
		tick TickType
		id   int
		name string
	}{
		{ODD_LOT_ASK_EXCH, 110, "ODD_LOT_ASK_EXCH"},
		{COMBO_IMPLIED_BID, 112, "COMBO_IMPLIED_BID"},
		{COMBO_IMPLIED_ASK, 113, "COMBO_IMPLIED_ASK"},
		{NOT_SET, 114, "NOT_SET"},
	}
	for _, c := range cases {
		if int(c.tick) != c.id {
			t.Errorf("%s = %d, want %d", c.name, c.tick, c.id)
		}
		if got := TickName(c.tick); got != c.name {
			t.Errorf("TickName(%d) = %q, want %q", c.id, got, c.name)
		}
	}
	if !IsPrice(COMBO_IMPLIED_BID) || !IsPrice(COMBO_IMPLIED_ASK) {
		t.Error("combo implied bid/ask must be price ticks, as in the C++ client")
	}
}

func TestApiSyncIncludeEarlyRoundTrip(t *testing.T) {
	order := NewOrder()
	order.IncludeEarly = true
	order.ConditionsIncludeEarly = true

	orderProto, err := createOrderProto(order)
	if err != nil {
		t.Fatal(err)
	}
	if orderProto.IncludeEarly == nil || !orderProto.GetIncludeEarly() {
		t.Error("IncludeEarly not encoded")
	}
	if orderProto.ConditionsIncludeEarly == nil || !orderProto.GetConditionsIncludeEarly() {
		t.Error("ConditionsIncludeEarly not encoded")
	}

	decoded := decodeOrder(1, &protobuf.Contract{}, orderProto)
	if !decoded.IncludeEarly || !decoded.ConditionsIncludeEarly {
		t.Errorf("decoded IncludeEarly=%v ConditionsIncludeEarly=%v, want true/true",
			decoded.IncludeEarly, decoded.ConditionsIncludeEarly)
	}

	// Unset flags are not sent.
	plain, err := createOrderProto(NewOrder())
	if err != nil {
		t.Fatal(err)
	}
	if plain.IncludeEarly != nil || plain.ConditionsIncludeEarly != nil {
		t.Error("unset early flags must not be encoded")
	}
}

func TestApiSyncValidateIncludeEarly(t *testing.T) {
	flag := true
	for _, field := range []string{"includeEarly", "conditionsIncludeEarly"} {
		orderProto := &protobuf.Order{}
		if field == "includeEarly" {
			orderProto.IncludeEarly = &flag
		} else {
			orderProto.ConditionsIncludeEarly = &flag
		}
		old := &clientSession{serverVersion: UNIFIED_VERSION_EARLY_SESSION - 1}
		if got := old.validateOrderParameters(orderProto); got != field {
			t.Errorf("server %d: validateOrderParameters = %q, want %q", old.serverVersion, got, field)
		}
		current := &clientSession{serverVersion: UNIFIED_VERSION_EARLY_SESSION}
		if got := current.validateOrderParameters(orderProto); got != "" {
			t.Errorf("server %d: validateOrderParameters = %q, want \"\"", current.serverVersion, got)
		}
	}
}

func TestApiSyncDecodeOrderStateNewFields(t *testing.T) {
	avg, cur := 101.25, 101.5
	qty, scale := "250", int32(3)
	strs := map[string]string{
		"brokerToClientAssignedNumber": "B2C-1",
		"exchangeToFund":               "NYSE",
		"recentSubmitModifyTime":       "20261206 10:00:00",
		"submitTime":                   "20261206 09:59:00",
		"routingStrategy":              "SMART",
		"assignedTo":                   "desk",
		"trailingKey":                  "TK",
		"crossType":                    "CT",
		"ticketOwnerSession":           "S1",
	}
	s := func(k string) *string { v := strs[k]; return &v }
	os := decodeOrderState(&protobuf.OrderState{
		AveragePrice:                 &avg,
		SubmittedQuantity:            &qty,
		CurrentPrice:                 &cur,
		BrokerToClientAssignedNumber: s("brokerToClientAssignedNumber"),
		ExchangeToFund:               s("exchangeToFund"),
		RecentSubmitModifyTime:       s("recentSubmitModifyTime"),
		SubmitTime:                   s("submitTime"),
		RoutingStrategy:              s("routingStrategy"),
		AssignedTo:                   s("assignedTo"),
		TrailingKey:                  s("trailingKey"),
		CrossType:                    s("crossType"),
		TicketOwnerSession:           s("ticketOwnerSession"),
		ScaleProgress:                &scale,
	})
	if os.AveragePrice != avg || os.CurrentPrice != cur || os.ScaleProgress != 3 {
		t.Errorf("numeric fields: got avg=%v cur=%v scale=%v", os.AveragePrice, os.CurrentPrice, os.ScaleProgress)
	}
	if os.SubmittedQuantity != StringToDecimal(qty) {
		t.Errorf("SubmittedQuantity = %v, want %v", os.SubmittedQuantity, qty)
	}
	got := map[string]string{
		"brokerToClientAssignedNumber": os.BrokerToClientAssignedNumber,
		"exchangeToFund":               os.ExchangeToFund,
		"recentSubmitModifyTime":       os.RecentSubmitModifyTime,
		"submitTime":                   os.SubmitTime,
		"routingStrategy":              os.RoutingStrategy,
		"assignedTo":                   os.AssignedTo,
		"trailingKey":                  os.TrailingKey,
		"crossType":                    os.CrossType,
		"ticketOwnerSession":           os.TicketOwnerSession,
	}
	for k, want := range strs {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

func TestApiSyncDecodeOrderStateUnsetDefaults(t *testing.T) {
	// Absent fields keep the UNSET defaults, like the legacy decoder and the official clients.
	os := decodeOrderState(&protobuf.OrderState{})
	if os.AveragePrice != UNSET_FLOAT || os.CurrentPrice != UNSET_FLOAT || os.CommissionAndFees != UNSET_FLOAT {
		t.Errorf("float fields: got avg=%v cur=%v commission=%v, want UNSET_FLOAT",
			os.AveragePrice, os.CurrentPrice, os.CommissionAndFees)
	}
	if os.SubmittedQuantity != UNSET_DECIMAL || os.SuggestedSize != UNSET_DECIMAL {
		t.Error("decimal fields must default to UNSET_DECIMAL")
	}
	if os.ScaleProgress != UNSET_INT {
		t.Errorf("ScaleProgress = %d, want UNSET_INT", os.ScaleProgress)
	}
}

type apiSyncErrorWrapper struct {
	Wrapper
	codes []int64
}

func (w *apiSyncErrorWrapper) Error(reqID int64, errTimeMs int64, errCode int64, errString string, advancedOrderRejectJson string) {
	w.codes = append(w.codes, errCode)
}

func TestApiSyncUndecodableProtobufIsReported(t *testing.T) {
	// A truncated length-delimited field cannot be parsed. Previously some handlers
	// panicked (which stopped the session); now the message is dropped and 594 reported.
	bad := []byte{0x0a, 0xff}
	msgIDs := map[string]int64{
		"ExecutionDetails":    EXECUTION_DATA,
		"ExecutionDetailsEnd": EXECUTION_DATA_END,
		"OpenOrderEnd":        OPEN_ORDER_END,
		"CompletedOrder":      COMPLETED_ORDER,
		"CompletedOrdersEnd":  COMPLETED_ORDERS_END,
		"TickPrice":           TICK_PRICE,
	}
	for name, msgID := range msgIDs {
		w := &apiSyncErrorWrapper{}
		d := &EDecoder{wrapper: w, serverVersion: MAX_CLIENT_VER}
		msg := binary.BigEndian.AppendUint32(nil, uint32(PROTOBUF_MSG_ID+msgID))
		msg = append(msg, bad...)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: panicked on undecodable protobuf: %v", name, r)
				}
			}()
			d.parseAndProcessMsg(msg)
		}()
		if len(w.codes) != 1 || w.codes[0] != ERROR_DECODING_PROTOBUF.Code {
			t.Errorf("%s: error codes %v, want [%d]", name, w.codes, ERROR_DECODING_PROTOBUF.Code)
		}
	}
}

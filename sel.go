package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

const selEndpoint = "http://localhost:4318/v1/logs"

type selEvent struct {
	name, id, hwType string
	severity         int
	body             string
	timeUnixNano     int64
}

type selEmitter struct {
	events  chan selEvent
	dropped atomic.Uint64
}

type selValue struct {
	StringValue string `json:"stringValue"`
}

type selAttribute struct {
	Key   string   `json:"key"`
	Value selValue `json:"value"`
}

type selLogRecord struct {
	TimeUnixNano   string          `json:"timeUnixNano"`
	SeverityNumber int             `json:"severityNumber"`
	SeverityText   string          `json:"severityText"`
	Body           selValue        `json:"body"`
	Attributes     [3]selAttribute `json:"attributes"`
}

type selRequest struct {
	ResourceLogs [1]struct {
		Resource  struct{} `json:"resource"`
		ScopeLogs [1]struct {
			Scope struct {
				Name string `json:"name"`
			} `json:"scope"`
			LogRecords [1]selLogRecord `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

func newSELEmitter() *selEmitter {
	emitter := &selEmitter{events: make(chan selEvent, 256)}
	go emitter.run()
	return emitter
}

// emit never waits for the collector; a full queue drops the event.
func (e *selEmitter) emit(name, id, hwType string, severity int, body string) {
	event := selEvent{name, id, hwType, severity, body, time.Now().UnixNano()}
	select {
	case e.events <- event:
	default:
		e.dropped.Add(1)
	}
}

func (e *selEmitter) run() {
	client := &http.Client{Timeout: 5 * time.Second}
	for event := range e.events {
		if err := sendSELEvent(client, event); err != nil {
			log.Printf("SEL export failed: %v", err)
		}
		if dropped := e.dropped.Swap(0); dropped != 0 {
			log.Printf("SEL export queue full: dropped %d events", dropped)
		}
	}
}

func sendSELEvent(client *http.Client, event selEvent) error {
	var payload selRequest
	scope := &payload.ResourceLogs[0].ScopeLogs[0]
	scope.Scope.Name = "sim-daemon.sel"
	scope.LogRecords[0] = selLogRecord{
		TimeUnixNano:   strconv.FormatInt(event.timeUnixNano, 10),
		SeverityNumber: event.severity,
		SeverityText:   selSeverityText(event.severity),
		Body:           selValue{StringValue: event.body},
		Attributes: [3]selAttribute{
			{Key: "event.name", Value: selValue{StringValue: event.name}},
			{Key: "hw.id", Value: selValue{StringValue: event.id}},
			{Key: "hw.type", Value: selValue{StringValue: event.hwType}},
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	request, err := http.NewRequest(http.MethodPost, selEndpoint, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("collector returned %s: %s", response.Status, responseBody)
	}
	if len(responseBody) != 0 {
		var result struct {
			PartialSuccess struct {
				RejectedLogRecords json.Number `json:"rejectedLogRecords"`
				ErrorMessage       string      `json:"errorMessage"`
			} `json:"partialSuccess"`
		}
		if err := json.Unmarshal(responseBody, &result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		if result.PartialSuccess.RejectedLogRecords != "" && result.PartialSuccess.RejectedLogRecords != "0" || result.PartialSuccess.ErrorMessage != "" {
			return fmt.Errorf("collector partial success: rejected=%s message=%s", result.PartialSuccess.RejectedLogRecords, result.PartialSuccess.ErrorMessage)
		}
	}
	return nil
}

func selSeverityText(severity int) string {
	switch {
	case severity >= 1 && severity <= 4:
		return "TRACE"
	case severity >= 5 && severity <= 8:
		return "DEBUG"
	case severity >= 9 && severity <= 12:
		return "INFO"
	case severity >= 13 && severity <= 16:
		return "WARN"
	case severity >= 17 && severity <= 20:
		return "ERROR"
	case severity >= 21 && severity <= 24:
		return "FATAL"
	default:
		return "UNSPECIFIED"
	}
}

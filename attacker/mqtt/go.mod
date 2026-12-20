module github.com/jacexh/ultron/attacker/mqtt/v3

go 1.25.0

require (
	github.com/eclipse/paho.mqtt.golang v1.5.2
	github.com/google/uuid v1.6.0
	github.com/jacexh/ultron/v3 v3.0.0
)

require (
	github.com/DataDog/sketches-go v1.4.8 // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sync v0.20.0 // indirect
	golang.org/x/sys v0.45.0 // indirect
	golang.org/x/text v0.37.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20251202230838-ff82c1b0f217 // indirect
	google.golang.org/grpc v1.79.3 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

// Until v3 is released, build against the core in this repository.
replace github.com/jacexh/ultron/v3 => ../..

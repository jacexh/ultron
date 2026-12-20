module github.com/jacexh/ultron/handler/influxdbv1/v3

go 1.25

require (
	github.com/influxdata/influxdb1-client v0.0.0-20200827194710-b269163b24ab
	github.com/jacexh/ultron/v3 v3.0.0
)

require (
	github.com/DataDog/sketches-go v1.4.8 // indirect
	golang.org/x/net v0.48.0 // indirect
	golang.org/x/sys v0.39.0 // indirect
	golang.org/x/text v0.32.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20251202230838-ff82c1b0f217 // indirect
	google.golang.org/grpc v1.79.3 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

// Until v3 is released, build against the core in this repository.
replace github.com/jacexh/ultron/v3 => ../..

module github.com/jacexh/ultron/handler/influxdbv1/v3

go 1.25

require github.com/jacexh/ultron/v3 v3.0.0

require (
	github.com/DataDog/sketches-go v1.4.8 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

// Until v3 is released, build against the core in this repository.
replace github.com/jacexh/ultron/v3 => ../..

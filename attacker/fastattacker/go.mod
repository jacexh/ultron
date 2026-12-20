module github.com/jacexh/ultron/attacker/fastattacker/v3

go 1.25.0

require (
	github.com/jacexh/ultron/v3 v3.0.0
	github.com/valyala/fasthttp v1.74.0
)

require (
	github.com/DataDog/sketches-go v1.4.8 // indirect
	github.com/klauspost/compress v1.20.0 // indirect
	github.com/molecule-man/go-brrr v1.0.1 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	golang.org/x/net v0.58.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20251202230838-ff82c1b0f217 // indirect
	google.golang.org/grpc v1.79.3 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

// Until v3 is released, build against the core in this repository.
replace github.com/jacexh/ultron/v3 => ../..

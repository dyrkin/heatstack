.PHONY: build-dashboard

build-dashboard:
	go run ./cmd/dashboard -config configs/config.yaml -output homeassistant/dashboard.generated.yaml

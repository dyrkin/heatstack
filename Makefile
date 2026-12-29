.PHONY: build-dashboard build-dashboard-overview

build-dashboard:
	go run ./cmd/dashboard -config configs/config.yaml -output homeassistant/dashboard.generated.yaml

build-dashboard-overview:
	go run ./cmd/dashboard -overview -config configs/config.yaml -template homeassistant/dashboard.overview.template.yaml -output homeassistant/dashboard.overview.generated.yaml -helpers-output homeassistant/dashboard.overview.helpers.generated.yaml

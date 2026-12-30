module github.com/lc/gau/v2

go 1.26.0

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/bobesa/go-domain-util v0.0.0-20190911083921-4033b5f7dd89
	github.com/deckarep/golang-set/v2 v2.3.0
	github.com/sirupsen/logrus v1.8.1
	github.com/spf13/pflag v1.1.0
	golang.org/x/net v0.65.0
)

require (
	github.com/stretchr/testify v1.4.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
)

retract (
	v2.0.7
	v2.0.3
	v2.0.2
	v2.0.1
)

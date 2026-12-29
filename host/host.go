package host

import (
	"errors"
	"os"
	"time"

	"github.com/Showmax/go-fqdn"
)

type Host struct {
	HostID        string `json:"host_id"`
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	Kernel        string `json:"kernel"`
	Core          string `json:"core"`
	Platform      string `json:"platform"`
	CPUs          int    `json:"cpus"`
	CPUVendor     string `json:"cpu_vendor"`
	CPUModel      string `json:"cpu_model"`
	Distribution  string `json:"distribution"`
	DistributorID string `json:"distributor_id"`
	Release       string `json:"release"`
	Codename      string `json:"codename"`
	Pfs           Pfs    `json:"pfs"`
}

// ErrHostnameTimeout is GetHostname's error when the resolver did not answer
// in time. os.Hostname needs no resolver, for a caller that can do with the
// name the host has of itself.
var ErrHostnameTimeout = errors.New("the resolver did not answer for the host's own name in time")

// hostnameTimeout bounds the lookup of GetHostname. A resolver that does not
// answer otherwise holds the caller for its own timeouts, minutes in all.
var hostnameTimeout = 2 * time.Second

// lookupFQDN reads the hosts file, then asks the resolver, with no limit of
// its own. A variable for the tests.
var lookupFQDN = fqdn.FqdnHostname

// GetHostname is the host's fully qualified name, from the hosts file or the
// resolver, or ErrHostnameTimeout after two seconds without an answer.
func GetHostname() (string, error) {
	type answer struct {
		name string
		err  error
	}
	// The lookup takes no context: one that is given up ends by itself, at
	// the resolver's own timeouts.
	answered := make(chan answer, 1)
	lookup := lookupFQDN
	go func() {
		name, err := lookup()
		answered <- answer{name, err}
	}()
	timeout := time.NewTimer(hostnameTimeout)
	defer timeout.Stop()
	select {
	case a := <-answered:
		if a.err != nil {
			return "", a.err
		}
		if a.name == "" {
			return "", errors.New("got an empty fqdn")
		}
		return a.name, nil
	case <-timeout.C:
		return "", ErrHostnameTimeout
	}
}

// recordedHostname is the name GetHost, GetPfs and GetVfs write into what
// they answer: GetHostname's, or the one the host has of itself when the
// resolver did not answer in time. What they read of the host, which a plan
// is applied from, does not wait on the resolver.
func recordedHostname() (string, error) {
	name, err := GetHostname()
	if errors.Is(err, ErrHostnameTimeout) {
		return os.Hostname()
	}
	return name, err
}

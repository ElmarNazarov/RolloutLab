package lab

import "testing"

// RL-NFR-02, RL-NFR-04: the reference-host series pins every lab container to the CPUs of the
// emulated reference host; without a CPU set the create request carries none.
func TestCPUSetPinsCreatedContainers(t *testing.T) {
	c := &DockerClient{}
	if err := c.SetCPUSet("0-7"); err != nil {
		t.Fatal(err)
	}
	host := c.createRequest(ContainerSpec{Name: "x", Image: "i", Network: "n", Aliases: []string{"a"}})["HostConfig"].(map[string]any)
	if host["CpusetCpus"] != "0-7" {
		t.Fatalf("CpusetCpus = %v", host["CpusetCpus"])
	}
}

func TestNoCPUSetByDefault(t *testing.T) {
	c := &DockerClient{}
	host := c.createRequest(ContainerSpec{Name: "x", Image: "i", Network: "n", Aliases: []string{"a"}})["HostConfig"].(map[string]any)
	if _, ok := host["CpusetCpus"]; ok {
		t.Fatalf("unexpected CpusetCpus %v", host["CpusetCpus"])
	}
}

func TestCPUSetRejectsMalformed(t *testing.T) {
	for _, ok := range []string{"", "0", "0-7", "0,2,4-6"} {
		if err := (&DockerClient{}).SetCPUSet(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"all", "0-", "-1", "0;rm", "1,,2", " 0-7", "7-0"} {
		c := &DockerClient{}
		if err := c.SetCPUSet(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if c.cpuset != "" {
			t.Errorf("%q stored after rejection", bad)
		}
	}
}

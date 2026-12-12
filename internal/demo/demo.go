// Package demo provides an in-memory SFTP server with sample files, for
// trying ferry and for tests without a real cluster.
package demo

import (
	"fmt"
	"net"
	"path"
	"strings"

	"github.com/pkg/sftp"
)

// Home is the remote working directory of the demo server.
const Home = "/home/demo"

// Client starts an in-memory SFTP server and returns a client connected to it.
func Client(seed bool) (*sftp.Client, error) {
	a, b := net.Pipe()
	srv := sftp.NewRequestServer(a, sftp.InMemHandler())
	go srv.Serve()
	c, err := sftp.NewClientPipe(b, b)
	if err != nil {
		return nil, err
	}
	if err := c.MkdirAll(Home); err != nil {
		return nil, err
	}
	if seed {
		if err := Seed(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Seed writes sample files, including names that are invalid on Windows.
func Seed(c *sftp.Client) error {
	var log strings.Builder
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&log, "[step %03d] loss=%.4f lr=1e-3\n", i, 1.0/float64(i))
	}
	files := map[string]string{
		"project/run.sh":                "#!/bin/bash\n#SBATCH --job-name=demo\n#SBATCH --time=01:00:00\n\nmodule load Python\nsrun python model.py --config config.json\n",
		"project/model.py":              "import json\n\n\ndef main(cfg: dict) -> None:\n    \"\"\"Run the model.\"\"\"\n    for step in range(cfg[\"steps\"]):\n        print(f\"step {step}\")\n\n\nif __name__ == \"__main__\":\n    main(json.load(open(\"config.json\")))\n",
		"project/config.json":           `{"steps":100,"species":["Bombus terrestris","Apis mellifera"],"grid":{"nx":200,"ny":200}}`,
		"project/data/measurements.csv": "site;date;temperature;species\nLeipzig;2026-05-01;14,2;Bombus terrestris\nHalle;2026-05-01;13,8;Apis mellifera\nJena;2026-05-02;15,1;\"Osmia bicornis\"\n",
		"project/data/Data.csv":         "a,b\n1,2\n",
		"project/data/data.csv":         "a,b\n3,4\n",
		"project/data/plot:v2?.txt":     "Name with : and ? – not allowed on Windows\n",
		"project/slurm-4711.out":        log.String(),
		"project/README.md":             "# Demo project\n\n- `run.sh` submits the job\n- `data/` holds measurements\n",
	}
	for name, content := range files {
		p := path.Join(Home, name)
		if err := c.MkdirAll(path.Dir(p)); err != nil {
			return err
		}
		f, err := c.Create(p)
		if err != nil {
			return err
		}
		if _, err := f.Write([]byte(content)); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

package models

type incidents struct {
	Service string `json:"service"`
	Logs    string `json:"logs"`
	Env     string `json:"environment"`
}

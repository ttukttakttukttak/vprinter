package winprinter

// DriverInfo describes an installed Windows printer driver and its PDL compatibility.
type DriverInfo struct {
	Name         string `json:"name"`
	Manufacturer string `json:"manufacturer"`
	DriverType   string `json:"driver_type"` // "PS", "PCL", "OTHER"
	DataFile     string `json:"data_file"`
	Recommended  bool   `json:"recommended"`
}

// PortInfo describes a Windows Standard TCP/IP printer port.
type PortInfo struct {
	Name        string `json:"name"`
	HostAddress string `json:"host_address"`
	PortNumber  int    `json:"port_number"`
	Protocol    string `json:"protocol"` // "RAW" or "LPR"
	SNMPEnabled bool   `json:"snmp_enabled"`
}

// PrinterInfo describes an installed local/network printer and its bound port details.
type PrinterInfo struct {
	Name        string `json:"name"`
	DriverName  string `json:"driver_name"`
	DriverType  string `json:"driver_type"` // "PS", "PCL", "OTHER"
	PortName    string `json:"port_name"`
	HostIP      string `json:"host_ip,omitempty"`
	PortNumber  int    `json:"port_number,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	SNMPEnabled bool   `json:"snmp_enabled"`
	Status      string `json:"status"`
	JobCount    int    `json:"job_count"`
	IsIPPrinter bool   `json:"is_ip_printer"`
}

// InboxDriverOption describes a Windows built-in driver that can be installed via Add-PrinterDriver.
type InboxDriverOption struct {
	Name        string `json:"name"`
	DriverType  string `json:"driver_type"`
	Description string `json:"description"`
}

// SystemInfo summarizes Windows Spooler, installed printers, TCP/IP ports, drivers, and local IPs.
type SystemInfo struct {
	OS            string              `json:"os"`
	IsAdmin       bool                `json:"is_admin"`
	SpoolerStatus string              `json:"spooler_status"`
	Printers      []PrinterInfo       `json:"printers"`
	Ports         []PortInfo          `json:"ports"`
	DriverDetails []DriverInfo        `json:"driver_details"`
	Drivers       []string            `json:"drivers"`
	InboxDrivers  []InboxDriverOption `json:"inbox_drivers"`
	LocalIPs      []string            `json:"local_ips"`
}

// InstallRequest defines parameters for registering or updating a software IP printer on Windows.
type InstallRequest struct {
	PrinterName string `json:"printer_name"`
	DriverName  string `json:"driver_name"`
	InfPath     string `json:"inf_path,omitempty"`
	HostIP      string `json:"host_ip"`
	PortNumber  int    `json:"port_number"`
	Protocol    string `json:"protocol"`             // "RAW" (default) or "LPR"
	QueueName   string `json:"queue_name,omitempty"` // LPR queue name (default "lp")
	SNMPEnabled bool   `json:"snmp_enabled"`
	PortName    string `json:"port_name,omitempty"`
}

// AdminActionPayload serializes privileged printer operations for UAC self-elevation.
type AdminActionPayload struct {
	Action      string         `json:"action"` // "install_printer", "uninstall_printer", "fix_snmp", "install_driver", "reset_spooler"
	InstallReq  InstallRequest `json:"install_req,omitempty"`
	PrinterName string         `json:"printer_name,omitempty"`
	PortName    string         `json:"port_name,omitempty"`
	DriverName  string         `json:"driver_name,omitempty"`
	InfPath     string         `json:"inf_path,omitempty"`
}

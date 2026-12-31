package system_setting

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// PortList is a list of ports and port ranges such as "443" and "8000-9000".
// The settings page used to store the ports as JSON numbers, so a number is
// read as the port it names.
type PortList []string

func (list *PortList) UnmarshalJSON(data []byte) error {
	var items []json.RawMessage
	if err := common.Unmarshal(data, &items); err != nil {
		return err
	}
	ports := make(PortList, len(items))
	for index, item := range items {
		switch common.GetJsonType(item) {
		case "string":
			if err := common.Unmarshal(item, &ports[index]); err != nil {
				return err
			}
		case "number":
			var port int
			if err := common.Unmarshal(item, &port); err != nil {
				return err
			}
			ports[index] = strconv.Itoa(port)
		default:
			return fmt.Errorf("invalid port: %s", item)
		}
	}
	*list = ports
	return nil
}

type FetchSetting struct {
	EnableSSRFProtection   bool     `json:"enable_ssrf_protection"` // 是否启用SSRF防护
	AllowPrivateIp         bool     `json:"allow_private_ip"`
	DomainFilterMode       bool     `json:"domain_filter_mode"`         // 域名过滤模式，true: 白名单模式，false: 黑名单模式
	IpFilterMode           bool     `json:"ip_filter_mode"`             // IP过滤模式，true: 白名单模式，false: 黑名单模式
	DomainList             []string `json:"domain_list"`                // domain format, e.g. example.com, *.example.com
	IpList                 []string `json:"ip_list"`                    // CIDR format
	AllowedPorts           PortList `json:"allowed_ports"`              // port range format, e.g. 80, 443, 8000-9000
	ApplyIPFilterForDomain bool     `json:"apply_ip_filter_for_domain"` // 对域名启用IP过滤（实验性）
}

var defaultFetchSetting = FetchSetting{
	EnableSSRFProtection:   true, // 默认开启SSRF防护
	AllowPrivateIp:         false,
	DomainFilterMode:       false,
	IpFilterMode:           false,
	DomainList:             []string{},
	IpList:                 []string{},
	AllowedPorts:           []string{"80", "443", "8080", "8443"},
	ApplyIPFilterForDomain: true,
}

func init() {
	// 注册到全局配置管理器
	config.GlobalConfig.Register("fetch_setting", &defaultFetchSetting)
}

func GetFetchSetting() *FetchSetting {
	return &defaultFetchSetting
}

package main

import (
	"serval/core/engine"
	"serval/core/hosts"
	"serval/locales"

	"github.com/egoist/mygo/ui"
)

const kindKnownHost = engine.KindKnownHost

type knownHost = engine.KnownHost

type vaultTrust = engine.VaultTrust

func knownHostID(host string) string { return engine.KnownHostID(host) }

func trustedAddress(h hosts.Host) string { return engine.TrustedAddress(h) }

// hasTrustRecord 报告这台主机有没有保存的信任记录。
func (a *app) hasTrustRecord(h hosts.Host) bool {
	_, ok, _ := a.vault.Get(knownHostID(trustedAddress(h)))
	return ok
}

// resetHostKey 删除主机的信任记录。服务器确实重装、换了密钥时用；下次连接重新核对指纹。
func (a *app) resetHostKey(h hosts.Host) {
	if err := a.vault.Delete(knownHostID(trustedAddress(h))); err != nil {
		a.notice.Set(err.Error())
		return
	}
	a.emitKnownHosts()
	a.notice.Set("")
	a.toast(ui.Toast{Title: locales.KnownHostKeyReset(h.Name), Description: locales.KnownRecheckNextTime()})
}

func (a *app) loadKnownHosts() ([]knownHost, error) {
	if a.vault == nil {
		return nil, nil
	}
	var list []knownHost
	if err := decodeAll(a.vault, kindKnownHost, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// knownHostsList 返回保险库里保存的全部主机信任记录。读取失败时返回错误，
// 不能显示成“没有记录”，否则用户会以为信任记录丢了。由 knownHostsMemo 按需缓存。
func (a *app) knownHostsList() ([]knownHost, error) {
	res := a.knownHostsMemo.Get()
	return res.items, res.err
}

// deleteKnownHost 从保险库里删除单条已知主机记录。
func (a *app) deleteKnownHost(host string) {
	if err := a.vault.Delete(knownHostID(host)); err != nil {
		a.settingsPanel.err.Set(err.Error())
		return
	}
	a.emitKnownHosts()
	a.notice.Set("")
	a.toast(ui.Toast{Title: locales.KnownHostKeyDeleted(host), Description: locales.KnownRecheckNextTime()})
}

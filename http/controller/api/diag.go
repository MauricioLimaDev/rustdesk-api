package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/global"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// Diag recebe os logs enviados pela versão Equipe (Appelsoft).
// Não usa banco: cada envio vira um arquivo de texto em <DIAG_DIR>/<id>/<data>.log,
// mais um info.json com o resumo do dispositivo. O painel lê essa pasta.
type Diag struct {
}

const diagLimiteCorpo = 8 << 20 // 8 MiB por envio

var diagIdValido = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// DiagDir é a pasta dos logs recebidos. Fica no volume de dados da API.
func DiagDir() string {
	if d := os.Getenv("RUSTDESK_API_DIAG_DIR"); d != "" {
		return d
	}
	return "/app/data/diag"
}

type diagArquivo struct {
	Nome     string `json:"nome"`
	Conteudo string `json:"conteudo"`
	Inicio   int64  `json:"inicio"`
}

type diagEnvio struct {
	Id         string        `json:"id"`
	Maquina    string        `json:"maquina"`
	Versao     string        `json:"versao"`
	Plataforma string        `json:"plataforma"`
	Motivo     string        `json:"motivo"`
	Uuid       string        `json:"uuid"`
	Arquivos   []diagArquivo `json:"arquivos"`
}

// DiagInfo é o resumo de cada dispositivo (info.json).
type DiagInfo struct {
	Id         string `json:"id"`
	Maquina    string `json:"maquina"`
	Usuario    string `json:"usuario"`
	Versao     string `json:"versao"`
	Plataforma string `json:"plataforma"`
	Ip         string `json:"ip"`
	Ultimo     string `json:"ultimo"`
	Motivo     string `json:"motivo"`
	Erros      int    `json:"erros"`
	Avisos     int    `json:"avisos"`
	Envios     int    `json:"envios"`
	// Equipe rodando sem instalar (sem serviço e sem atualização). Vem do _pc.txt.
	NaoInstalada bool `json:"nao_instalada"`
	// Último sinal da Equipe (abrir, a cada 15 min, fechar), mesmo sem log novo.
	Contato string `json:"contato"`
}

// ContarNiveis conta linhas de erro e aviso no padrão do log do RustDesk (" ERROR ", " WARN ").
func ContarNiveis(texto string) (erros, avisos int) {
	for _, l := range strings.Split(texto, "\n") {
		switch {
		case strings.Contains(l, " ERROR ") || strings.Contains(l, "[ERROR]"):
			erros++
		case strings.Contains(l, " WARN ") || strings.Contains(l, "[WARN]"):
			avisos++
		}
	}
	return
}

// Logs recebe um envio. Rota em /api/diag/logs, com o token do usuário logado na Equipe.
func (d *Diag) Logs(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, diagLimiteCorpo)
	var e diagEnvio
	if err := json.NewDecoder(c.Request.Body).Decode(&e); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "corpo inválido"})
		return
	}
	if !diagIdValido.MatchString(e.Id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "id inválido"})
		return
	}
	usuario, ok := diagAutor(c, e.Id, e.Uuid)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "dispositivo não reconhecido"})
		return
	}
	pasta := filepath.Join(DiagDir(), e.Id)
	if err := os.MkdirAll(pasta, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "falha ao gravar"})
		return
	}
	agora := time.Now()
	var sb strings.Builder
	fmt.Fprintf(&sb, "### Envio %s | id %s | máquina %s | usuário %s | versão %s | %s | motivo %s | ip %s\n",
		agora.Format("2006-01-02 15:04:05"), e.Id, e.Maquina, usuario, e.Versao, e.Plataforma, e.Motivo, c.ClientIP())
	for _, a := range e.Arquivos {
		fmt.Fprintf(&sb, "\n===== %s (a partir do byte %d) =====\n", filepath.Base(a.Nome), a.Inicio)
		sb.WriteString(a.Conteudo)
		if !strings.HasSuffix(a.Conteudo, "\n") {
			sb.WriteString("\n")
		}
	}
	texto := sb.String()
	nome := agora.Format("20060102-150405") + ".log"
	if err := os.WriteFile(filepath.Join(pasta, nome), []byte(texto), 0o644); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "falha ao gravar"})
		return
	}
	erros, avisos := ContarNiveis(texto)
	info := DiagInfo{}
	if b, err := os.ReadFile(filepath.Join(pasta, "info.json")); err == nil {
		_ = json.Unmarshal(b, &info)
	}
	info.Id = e.Id
	info.Maquina = e.Maquina
	if usuario != "" {
		info.Usuario = usuario
	}
	info.Versao = e.Versao
	info.Plataforma = e.Plataforma
	info.Ip = c.ClientIP()
	info.Ultimo = agora.Format("2006-01-02 15:04:05")
	info.Contato = info.Ultimo
	info.Motivo = e.Motivo
	info.Erros = erros
	info.Avisos = avisos
	info.Envios++
	if strings.Contains(texto, "===== _pc.txt") {
		info.NaoInstalada = strings.Contains(texto, "Instalação: NÃO INSTALADA")
	}
	if b, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(filepath.Join(pasta, "info.json"), b, 0o644)
	}
	DiagLimpar(pasta)
	global.Logger.Info(fmt.Sprintf("Diag: logs recebidos de %s (%s), %d bytes", e.Id, usuario, len(texto)))
	c.JSON(http.StatusOK, gin.H{"result": "ok", "arquivo": nome})
}

// DiagLimpar apaga envios com mais de 60 dias e mantém no máximo 300 por dispositivo.
func DiagLimpar(pasta string) {
	itens, err := os.ReadDir(pasta)
	if err != nil {
		return
	}
	var logs []string
	limite := time.Now().AddDate(0, 0, -60)
	for _, it := range itens {
		if it.IsDir() || !strings.HasSuffix(it.Name(), ".log") {
			continue
		}
		if st, err := it.Info(); err == nil && st.ModTime().Before(limite) {
			_ = os.Remove(filepath.Join(pasta, it.Name()))
			continue
		}
		logs = append(logs, it.Name())
	}
	// ReadDir devolve em ordem de nome, que é a ordem de data.
	for len(logs) > 300 {
		_ = os.Remove(filepath.Join(pasta, logs[0]))
		logs = logs[1:]
	}
}

type diagPing struct {
	Id           string `json:"id"`
	Maquina      string `json:"maquina"`
	Versao       string `json:"versao"`
	Plataforma   string `json:"plataforma"`
	Motivo       string `json:"motivo"`
	NaoInstalada bool   `json:"nao_instalada"`
	Uuid         string `json:"uuid"`
}

// Ping: sinal da Equipe (abrir, a cada 15 min, fechar) com a versão em uso.
// Só atualiza o info.json (sem criar arquivo de log). Rota /api/diag/ping.
func (d *Diag) Ping(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024)
	var p diagPing
	if err := json.NewDecoder(c.Request.Body).Decode(&p); err != nil || !diagIdValido.MatchString(p.Id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "corpo inválido"})
		return
	}
	pasta := filepath.Join(DiagDir(), p.Id)
	if err := os.MkdirAll(pasta, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "falha ao gravar"})
		return
	}
	info := DiagInfo{}
	if b, err := os.ReadFile(filepath.Join(pasta, "info.json")); err == nil {
		_ = json.Unmarshal(b, &info)
	}
	usuario, ok := diagAutor(c, p.Id, p.Uuid)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "dispositivo não reconhecido"})
		return
	}
	info.Id = p.Id
	if usuario != "" {
		info.Usuario = usuario
	}
	if p.Maquina != "" {
		info.Maquina = p.Maquina
	}
	if p.Versao != "" {
		info.Versao = p.Versao
	}
	if p.Plataforma != "" {
		info.Plataforma = p.Plataforma
	}
	info.NaoInstalada = p.NaoInstalada
	info.Ip = c.ClientIP()
	info.Contato = time.Now().Format("2006-01-02 15:04:05")
	info.Motivo = p.Motivo
	if b, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(filepath.Join(pasta, "info.json"), b, 0o644)
	}
	c.JSON(http.StatusOK, gin.H{"result": "ok"})
}

// diagAutor identifica quem envia. Com login (rota com RustAuth): o usuário da conta.
// Sem login (rotas *-dispositivo): o ID e o UUID precisam bater com um dispositivo já
// registrado (o sysinfo grava os dois). O usuário é o dono do dispositivo, se houver.
func diagAutor(c *gin.Context, id, uuid string) (string, bool) {
	if u := service.AllService.UserService.CurUser(c); u != nil {
		return u.Username, true
	}
	if uuid == "" {
		return "", false
	}
	p := service.AllService.PeerService.FindById(id)
	if p == nil || p.Uuid == "" || p.Uuid != uuid {
		return "", false
	}
	if p.UserId > 0 {
		if u := service.AllService.UserService.InfoById(p.UserId); u != nil && u.Username != "" {
			return u.Username, true
		}
	}
	return "", true
}

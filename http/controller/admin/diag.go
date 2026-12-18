package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lejianwen/rustdesk-api/v2/http/controller/api"
	"github.com/lejianwen/rustdesk-api/v2/http/response"
	"github.com/lejianwen/rustdesk-api/v2/service"
)

// Diag: tela "Diagnóstico" do painel. Lê os logs que a Equipe envia (ver api.Diag).
type Diag struct {
}

var (
	diagId   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	diagNome = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}\.log$`)
)

type diagEnvioItem struct {
	Nome    string `json:"nome"`
	Data    string `json:"data"`
	Tamanho int64  `json:"tamanho"`
	Erros   int    `json:"erros"`
	Avisos  int    `json:"avisos"`
}

// Lista devolve um resumo por dispositivo, do envio mais recente para o mais antigo.
func (d *Diag) Lista(c *gin.Context) {
	itens := []api.DiagInfo{}
	pastas, _ := os.ReadDir(api.DiagDir())
	for _, p := range pastas {
		if !p.IsDir() || !diagId.MatchString(p.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(api.DiagDir(), p.Name(), "info.json"))
		if err != nil {
			continue
		}
		var info api.DiagInfo
		if json.Unmarshal(b, &info) == nil {
			itens = append(itens, info)
		}
	}
	sort.Slice(itens, func(i, j int) bool { return recente(itens[i]) > recente(itens[j]) })
	response.Success(c, itens)
}

// Envios lista os envios de um dispositivo (mais recentes primeiro).
func (d *Diag) Envios(c *gin.Context) {
	id := c.Query("id")
	if !diagId.MatchString(id) {
		response.Fail(c, 404, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	pasta := filepath.Join(api.DiagDir(), id)
	arquivos, _ := os.ReadDir(pasta)
	itens := []diagEnvioItem{}
	for i := len(arquivos) - 1; i >= 0; i-- {
		a := arquivos[i]
		if a.IsDir() || !diagNome.MatchString(a.Name()) {
			continue
		}
		st, err := a.Info()
		if err != nil {
			continue
		}
		item := diagEnvioItem{Nome: a.Name(), Data: st.ModTime().Format("2006-01-02 15:04:05"), Tamanho: st.Size()}
		if b, err := os.ReadFile(filepath.Join(pasta, a.Name())); err == nil {
			item.Erros, item.Avisos = api.ContarNiveis(string(b))
		}
		itens = append(itens, item)
	}
	response.Success(c, itens)
}

// Arquivo devolve o texto de um envio. Com ?baixar=1 sai como anexo.
// Com ?filtro=erros devolve só as linhas de erro e aviso (e os cabeçalhos).
func (d *Diag) Arquivo(c *gin.Context) {
	id, nome := c.Query("id"), c.Query("nome")
	if !diagId.MatchString(id) || !diagNome.MatchString(nome) {
		response.Fail(c, 404, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	caminho := filepath.Join(api.DiagDir(), id, nome)
	if c.Query("baixar") == "1" {
		if _, err := os.Stat(caminho); err != nil {
			response.Fail(c, 404, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		c.FileAttachment(caminho, id+"-"+nome)
		return
	}
	b, err := os.ReadFile(caminho)
	if err != nil {
		response.Fail(c, 404, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	texto := string(b)
	if c.Query("filtro") == "erros" {
		var sb strings.Builder
		for _, l := range strings.Split(texto, "\n") {
			if strings.HasPrefix(l, "###") || strings.HasPrefix(l, "=====") ||
				strings.Contains(l, " ERROR ") || strings.Contains(l, " WARN ") ||
				strings.Contains(l, "[ERROR]") || strings.Contains(l, "[WARN]") {
				sb.WriteString(l)
				sb.WriteString("\n")
			}
		}
		texto = sb.String()
	}
	response.Success(c, gin.H{"texto": texto})
}

// versaoMenor: "1.5.3" < "1.5.3.46" (partes que faltam valem 0).
func versaoMenor(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(strings.TrimSpace(pa[i]))
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(strings.TrimSpace(pb[i]))
		}
		if x != y {
			return x < y
		}
	}
	return false
}

// VersaoEquipePublicada: número gravado pelo build ao publicar (equipe.exe.versao).
func VersaoEquipePublicada() string {
	b, err := os.ReadFile(filepath.Join(downloadsDir(), "equipe.exe.versao"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

type diagAvisoMaquina struct {
	Id           string `json:"id"`
	Maquina      string `json:"maquina"`
	Versao       string `json:"versao"`
	NaoInstalada bool   `json:"nao_instalada"`
	Ultimo       string `json:"ultimo"`
}

// MeuAviso: máquinas do usuário logado com a Equipe desatualizada ou sem instalar.
// Usa o que a própria Equipe enviou ao Diagnóstico nos últimos 15 dias. Qualquer usuário.
func (d *Diag) MeuAviso(c *gin.Context) {
	publicada := VersaoEquipePublicada()
	maquinas := []diagAvisoMaquina{}
	u := service.AllService.UserService.CurUser(c)
	if u == nil {
		response.Success(c, gin.H{"versao_publicada": publicada, "maquinas": maquinas})
		return
	}
	limite := time.Now().AddDate(0, 0, -15).Format("2006-01-02 15:04:05")
	pastas, _ := os.ReadDir(api.DiagDir())
	for _, p := range pastas {
		if !p.IsDir() || !diagId.MatchString(p.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(api.DiagDir(), p.Name(), "info.json"))
		if err != nil {
			continue
		}
		var info api.DiagInfo
		if json.Unmarshal(b, &info) != nil || info.Usuario != u.Username || recente(info) < limite {
			continue
		}
		// Só Windows: a versão publicada é a do equipe.exe.
		if pl := strings.ToLower(info.Plataforma); strings.Contains(pl, "mac") || strings.Contains(pl, "linux") {
			continue
		}
		atrasada := publicada != "" && info.Versao != "" && versaoMenor(info.Versao, publicada)
		if atrasada || info.NaoInstalada {
			maquinas = append(maquinas, diagAvisoMaquina{p.Name(), info.Maquina, info.Versao, info.NaoInstalada, info.Ultimo})
		}
	}
	response.Success(c, gin.H{"versao_publicada": publicada, "maquinas": maquinas})
}

// recente: data mais nova entre o último envio de logs e o último sinal (ping).
func recente(i api.DiagInfo) string {
	if i.Contato > i.Ultimo {
		return i.Contato
	}
	return i.Ultimo
}

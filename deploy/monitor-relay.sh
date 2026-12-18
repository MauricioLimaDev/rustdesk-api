#!/usr/bin/env bash
# Monitor do relay (hbbr) da VPS, para a tela Diagnóstico do painel.
#
# A cada 5 segundos grava:
#   - tráfego total da placa de rede (Mbit/s) e quantas conexões estão no relay;
#   - por conexão: IP, Mbit/s recebidos e enviados, atraso (rtt) e retransmissões.
#     Conexão com atraso alto ou retransmitindo sai como WARN (conta no painel).
# A cada 60 segundos junta as linhas novas do log do hbbr (início e fim de acessos).
#
# Um arquivo por hora em api-data/diag/vps-relay/AAAAMMDD-HH0000.log; o painel mostra
# como a máquina "VPS (relay)". A API apaga com mais de 60 dias ou acima de 300 arquivos.
#
# Instalar ou atualizar (uma vez, como root, na pasta ~/rustdesk):
#   bash monitor-relay.sh --instalar
set -u
# Horário de Brasília, igual aos logs dos técnicos (a VPS roda em UTC).
export TZ="${TZ_MONITOR:-America/Sao_Paulo}"

BASE="${RUSTDESK_DIR:-/root/rustdesk}"
DIR="$BASE/api-data/diag/vps-relay"
PORTA=21117
PASSO=5
RTT_ALTO=250 # ms

if [ "${1:-}" = "--instalar" ]; then
  destino="$BASE/monitor-relay.sh"
  if [ "$(realpath "$0")" != "$(realpath -m "$destino")" ]; then
    cp "$0" "$destino"
  fi
  chmod +x "$destino"
  cat >/etc/systemd/system/monitor-relay.service <<EOF
[Unit]
Description=Monitor do relay RustDesk (Diagnostico do painel)
After=network-online.target docker.service

[Service]
Environment=RUSTDESK_DIR=$BASE
ExecStart=/bin/bash $destino
Restart=always
RestartSec=10
Nice=10

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable monitor-relay.service >/dev/null 2>&1
  systemctl restart monitor-relay.service
  sleep 2
  systemctl --no-pager --lines=0 status monitor-relay.service | head -3
  echo "Gravando em $DIR (aparece no painel em Sistema > Diagnóstico como 'VPS (relay)')."
  exit 0
fi

mkdir -p "$DIR"
IFACE=$(ip route | awk '/default/{print $5; exit}')

ler_iface() {
  sed 's/:/ /' /proc/net/dev | awk -v i="$IFACE" '$1==i{print $2, $10}'
}

# Uma linha por conexão: ip:porta recebidos enviados rtt retrans_total
ler_conexoes() {
  ss -tinH state established "( sport = :$PORTA )" 2>/dev/null | awk '
    /^[ \t]/ {
      rtt = "-"; rx = 0; tx = 0; re = 0
      if (match($0, / rtt:[0-9.]+/)) rtt = substr($0, RSTART + 5, RLENGTH - 5)
      if (match($0, /bytes_received:[0-9]+/)) rx = substr($0, RSTART + 15, RLENGTH - 15)
      if (match($0, /bytes_acked:[0-9]+/)) tx = substr($0, RSTART + 12, RLENGTH - 12)
      if (match($0, /retrans:[0-9]+\/[0-9]+/)) { split(substr($0, RSTART + 8, RLENGTH - 8), a, "/"); re = a[2] }
      if (par != "") print par, rx, tx, rtt, re
      par = ""
      next
    }
    { par = $NF }'
}

mbit() { awk -v b="$1" -v s="$PASSO" 'BEGIN { if (b < 0) b = 0; printf "%.2f", b * 8 / s / 1000000 }'; }

atualizar_info() {
  local arq="$1" agora="$2"
  local erros avisos envios
  erros=$(grep -c " ERROR " "$arq" 2>/dev/null || true)
  avisos=$(grep -c " WARN " "$arq" 2>/dev/null || true)
  envios=$(find "$DIR" -maxdepth 1 -name '*.log' | wc -l)
  cat >"$DIR/info.json.tmp" <<EOF
{"id":"vps-relay","maquina":"VPS (relay)","usuario":"monitor-relay","versao":"monitor 1","plataforma":"linux","ip":"","ultimo":"$agora","motivo":"monitor","erros":${erros:-0},"avisos":${avisos:-0},"envios":$envios}
EOF
  mv "$DIR/info.json.tmp" "$DIR/info.json"
}

declare -A PRX PTX PRE
read -r RX1 TX1 < <(ler_iface)
ULT_HBBR=$(date +%s)
ciclo=0

while sleep "$PASSO"; do
  ciclo=$((ciclo + 1))
  agora=$(date '+%Y-%m-%d %H:%M:%S')
  arq="$DIR/$(date +%Y%m%d-%H0000).log"
  read -r RX2 TX2 < <(ler_iface)
  total_in=$(mbit $((RX2 - RX1)))
  total_out=$(mbit $((TX2 - TX1)))
  RX1=$RX2
  TX1=$TX2

  detalhes=""
  n=0
  unset NRX NTX NRE
  declare -A NRX NTX NRE
  while read -r par rx tx rtt re; do
    [ -z "$par" ] && continue
    n=$((n + 1))
    ip=${par%:*}
    drx=$((rx - ${PRX[$par]:-$rx}))
    dtx=$((tx - ${PTX[$par]:-$tx}))
    dre=$((re - ${PRE[$par]:-$re}))
    NRX[$par]=$rx
    NTX[$par]=$tx
    NRE[$par]=$re
    nivel="INFO"
    obs=""
    if [ "$rtt" != "-" ] && awk -v r="$rtt" -v l="$RTT_ALTO" 'BEGIN { exit !(r >= l) }'; then
      nivel="WARN"
      obs=" ATRASO ALTO"
    fi
    if [ "$dre" -gt 0 ]; then
      nivel="WARN"
      obs="$obs RETRANSMITINDO"
    fi
    # Conexão parada e sem problema não polui o log.
    if [ "$nivel" = "INFO" ] && [ "$drx" -le 0 ] && [ "$dtx" -le 0 ]; then
      continue
    fi
    detalhes+="[$agora] $nivel   conexao $ip recebe $(mbit "$drx") Mbit/s envia $(mbit "$dtx") Mbit/s rtt ${rtt} ms retrans +$dre$obs"$'\n'
  done < <(ler_conexoes)

  unset PRX PTX PRE
  declare -A PRX PTX PRE
  for k in "${!NRX[@]}"; do
    PRX[$k]=${NRX[$k]}
    PTX[$k]=${NTX[$k]}
    PRE[$k]=${NRE[$k]}
  done

  {
    echo "[$agora] INFO total entrada $total_in Mbit/s saida $total_out Mbit/s conexoes relay $n (acessos ~$((n / 2)))"
    printf '%s' "$detalhes"
    if [ $((ciclo % 12)) -eq 0 ]; then
      agora_s=$(date +%s)
      docker logs --since "$ULT_HBBR" hbbr 2>&1 | sed "s/^/[$agora] HBBR  /"
      ULT_HBBR=$agora_s
    fi
  } >>"$arq"

  if [ $((ciclo % 12)) -eq 0 ] || [ "$ciclo" -eq 1 ]; then
    atualizar_info "$arq" "$agora"
  fi
done

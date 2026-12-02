package provision

import (
	"errors"
	"log"
	"os"
	"path"
	"strconv"
	"strings"

	"mchost/internal/lifecycle"
	"mchost/internal/store"
)

const (
	voiceKeyPort        = "port"
	voiceKeyBindAddress = "bind_address"
	voiceKeyVoiceHost   = "voice_host"
)

const (
	// Paper/Purpur/Spigot кладут конфиг плагина в plugins/, Fabric/Quilt/NeoForge —
	// мод в config/. Какой из двух путей живой, определяем НАЛИЧИЕМ ФАЙЛА, а не
	// типом ядра: манифест модпака врёт про лоадер (класс copperridge, 2026-08-05),
	// и вывод «FABRIC ⇒ config/» ошибётся ровно там, где всё и ломается.
	voiceChatPluginRelPath = "plugins/voicechat/voicechat-server.properties"
	voiceChatModRelPath    = "config/voicechat/voicechat-server.properties"

	// Порт simple-voice-chat по умолчанию. Это же значение предлагает пресет
	// «Voice» в панели (web/components/server/ExtraPorts.tsx) — по нему и
	// опознаём строку доп-порта, которой владелец выразил намерение.
	voiceChatContainerPort = 24454
)

// propertyValue возвращает значение ключа из .properties-текста. Строки,
// начинающиеся с '#' или '!', — комментарии: у simple-voice-chat закомментированный
// дефолт лежит прямо над живым ключом, и чтение комментария как значения дало бы
// решение «чинить» там, где всё в порядке.
// Возвращает ПОСЛЕДНЕЕ активное вхождение ключа, как и Java Properties.load():
// если ключ встречается несколько раз, Java читает значение последнего, поэтому
// наша проверка «уже ли правильное значение в файле?» должна смотреть туда же.
func propertyValue(src []byte, key string) (string, bool) {
	var lastValue string
	var found bool
	for _, line := range strings.Split(string(src), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "!") {
			continue
		}
		k, v, ok := strings.Cut(t, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		lastValue = strings.TrimSpace(v)
		found = true
	}
	return lastValue, found
}

// spliceProperties проставляет wants в src: существующий ключ заменяется НА МЕСТЕ,
// отсутствующий дописывается в конец. Всё остальное — порядок строк, комментарии,
// пустые строки, чужие ключи — сохраняется побайтово.
//
// Почему сплайс, а не «сгенерировать файл заново»: файл принадлежит владельцу
// сервера, в нём ~40 ключей и его же комментарии. Урок ADR-0069: обратная
// сериализация чужого конфига сносит комментарии (83 строки из 135 на живой
// фикстуре velocity.toml).
//
// Идемпотентность обязана быть свойством функции, а не совпадением: первая версия
// склейки в ADR-0069 ломала файл на втором проходе, потому что нормализация
// пробелов наследовалась от входа. Здесь выходная строка собирается всегда одинаково
// — `key=value`, без пробелов вокруг '='.
func spliceProperties(src []byte, wants map[string]string) []byte {
	if len(wants) == 0 {
		return src
	}
	lines := strings.Split(string(src), "\n")
	seen := make(map[string]bool, len(wants))
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "!") {
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v, want := wants[k]
		if !want {
			continue
		}
		lines[i] = k + "=" + v
		seen[k] = true
	}
	// Дописываем недостающие ключи в детерминированном порядке: map-итерация
	// случайна, а тест на идемпотентность сравнивает байты.
	for _, k := range []string{voiceKeyPort, voiceKeyBindAddress, voiceKeyVoiceHost} {
		v, want := wants[k]
		if !want || seen[k] {
			continue
		}
		// Вставляем перед хвостовой пустой строкой, если файл кончается на \n,
		// чтобы не плодить пустые строки от прогона к прогону.
		if n := len(lines); n > 0 && strings.TrimSpace(lines[n-1]) == "" {
			lines = append(lines[:n-1], k+"="+v, lines[n-1])
		} else {
			lines = append(lines, k+"="+v)
		}
		seen[k] = true
	}
	return []byte(strings.Join(lines, "\n"))
}

// voiceChatWants решает, какие из трёх ключей ОБЯЗАНЫ измениться. Пустая карта =
// файл уже рабочий, и трогать его нельзя: конфиг принадлежит владельцу сервера,
// а лишняя запись меняет mtime и лезет в чужой файл без причины.
//
// Критерий один и тот же для всех трёх: правим только то, что не может работать
// по конструкции, а не то, что мы написали бы иначе.
//
// udpRows — контейнерный порт → host-порт по ВСЕМ опубликованным udp-строкам
// сервера, а не одна пара чисел. Разница принципиальна: строка udp/24454 — это
// ТРИГГЕР («владелец завёл голос»), но не единственный адресат. Владелец волен
// увести плагин на другой свой udp-ряд, и такой конфиг работает — Docker
// форвардит его так же. Свести решение к 24454 значило бы гасить рабочий голос
// ровно тем механизмом, который заведён, чтобы его чинить (свип флота
// 2026-08-21: три сервера несут по два udp-ряда).
//
// Предусловие: udpRows содержит voiceChatContainerPort — writeVoiceChatConfig
// заходит сюда только найдя эту строку, и она же служит фолбэком ниже.
func voiceChatWants(src []byte, udpRows map[int]int, srv store.Server) map[string]string {
	wants := map[string]string{}

	// port: рабочим считается ЛЮБОЙ контейнерный порт, который опубликован
	// udp-строкой этого сервера, — туда Docker форвардит по-настоящему.
	// Сравниваем числово: port=024454 и контейнерный 24454 — то же самое.
	// Всё прочее (host-порт из панели, игровой порт, -1 = «взять порт
	// сервера») никуда не форвардится и чинится дефолтом SVC 24454.
	containerPort := voiceChatContainerPort
	portOK := false
	if cur, ok := propertyValue(src, voiceKeyPort); ok {
		if parsed, err := strconv.Atoi(cur); err == nil {
			if _, published := udpRows[parsed]; published {
				containerPort = parsed
				portOK = true
			}
		}
	}
	if !portOK {
		wants[voiceKeyPort] = strconv.Itoa(containerPort)
	}

	// bind_address: пусто и вайлдкард — рабочие значения. Хостнейм — нет:
	// плагин логирует "Failed to bind to address, binding to wildcard IP instead".
	// Отсутствие ключа тоже означает вайлдкард, поэтому дописывать его не нужно.
	if cur, ok := propertyValue(src, voiceKeyBindAddress); ok && !voiceBindAddressOK(cur) {
		wants[voiceKeyBindAddress] = ""
	}

	// voice_host: сюда плагин отдаёт клиенту адрес голоса. Решает ПОРТ —
	// он должен совпасть с host-портом ТОЙ САМОЙ строки, на которой сидит
	// плагин (см. containerPort выше), а не строки 24454 всегда. Хост
	// оставляем владельцу — на elmsmp там живёт легаси-алиас ноды, и он
	// работает — ЗА ИСКЛЮЧЕНИЕМ former primary этого сервера, который
	// оставляет после себя ренейм и который перестаёт резолвиться по
	// истечении холда (ADR-0083). Решение по форме, поэтому продолжает
	// совпадать и после того, как алиас будет выметен свипом.
	hostPort := udpRows[containerPort]
	voiceHostVal, _ := propertyValue(src, voiceKeyVoiceHost)
	host, port, ok := splitHostPort(voiceHostVal)
	if !ok || port != hostPort || store.IsFormerPrimaryHostname(srv, host) {
		wants[voiceKeyVoiceHost] = srv.Hostname + ":" + strconv.Itoa(hostPort)
	}
	return wants
}

func voiceBindAddressOK(v string) bool {
	switch strings.TrimSpace(v) {
	case "", "0.0.0.0", "::", "[::]":
		return true
	}
	return false
}

// splitHostPort разбирает "host:port" из voice_host. Комментарий самого плагина
// в конфиге — первоисточник: "voice_host … may also include a port". Значение без
// порта не годится: клиент пойдёт на порт по умолчанию, которого снаружи нет.
// Отказывает на неоднозначном разборе: голый IPv6 адрес (без скобок) нельзя
// разделить на хост и порт надёжно, поскольку оба содержат двоеточие.
func splitHostPort(v string) (host string, port int, ok bool) {
	v = strings.TrimSpace(v)
	i := strings.LastIndex(v, ":")
	if i < 0 {
		return "", 0, false
	}
	p, err := strconv.Atoi(v[i+1:])
	if err != nil {
		return "", 0, false
	}

	// Если в левой части найдено двоеточие и значение не начинается с '[',
	// это голый IPv6: нельзя различить, где адрес и где порт. Отказываем.
	hostPart := v[:i]
	if !strings.HasPrefix(v, "[") && strings.Contains(hostPart, ":") {
		return "", 0, false
	}

	return hostPart, p, true
}

// voiceChatConfigPaths возвращает пути ко ВСЕМ существующим конфигам SVC под
// dataDir. Обычно один: Paper/Purpur/Spigot → plugins/, Fabric/Quilt/NeoForge
// → config/. Изредка оба сразу — конверсия лоадера (Paper→Fabric и обратно)
// оставляет старый файл на диске нетронутым, а плагин уже пишет новый.
//
// Различать «какой из двух живой» по объявленному типу сервера нельзя —
// ровно по той причине, по которой путь вообще ищется наличием файла, а не
// типом ядра: манифест модпака врёт про лоадер (класс copperridge, 2026-08-05).
// Поэтому при находке обоих файлов вызывающий код чинит ОБА: почта в мёртвый
// файл ничего не стоит (его не читает никто), а угадать неверно стоит клиенту
// голосового чата — то есть ровно то, что эта фича должна убрать.
//
// Пустой срез — плагин ещё ни разу не грузился и файла нет ни по одному пути.
//
// Пути — относительные, внутри джейла (os.OpenRoot, jailfs.go). Симлинк на
// файле или на каталоге, уводящий за пределы data-dir, — ошибка, а не «файла
// нет»: до джейла os.Stat шёл по такой ссылке, и чтение-сплайс-запись уезжали
// за пределы каталога владельца (sec-01).
func voiceChatConfigPaths(j *jail) ([]string, error) {
	var found []string
	for _, rel := range []string{voiceChatPluginRelPath, voiceChatModRelPath} {
		st, err := j.root.Stat(rel)
		switch {
		case err == nil:
			if !st.IsDir() {
				found = append(found, rel)
			}
		case errors.Is(err, os.ErrNotExist):
		default:
			return nil, err
		}
	}
	return found, nil
}

// writeVoiceChatConfig доводит три ключа конфига simple-voice-chat до значений,
// которые могут работать. Вызывается из EnsureCurrent (PreStart-хук): контейнер
// ещё не запущен, плагин выгружен и не может переписать файл под нами — ровно
// этим свойством пользовались все семь ручных починок этого класса.
//
// host-порт берётся из extra — из той же карты, которую Docker сейчас опубликует.
// Пересчитывать формулу ExtraHostPort рядом нельзя: два независимых вычисления
// одного числа однажды разъедутся, а разъедутся они молча.
func writeVoiceChatConfig(srv store.Server, dataDir string, extra []lifecycle.PortMapping) error {
	// Карта ВСЕХ опубликованных udp-строк, а не только 24454: решение о том,
	// что «не может работать», принимается против всей карты (см.
	// voiceChatWants). Первое вхождение выигрывает — детерминированно и
	// совпадает с прежним поведением «взять первую подходящую строку».
	udpRows := map[int]int{}
	for _, m := range extra {
		if m.Proto != "udp" {
			continue // simple-voice-chat говорит по UDP; tcp-строка того же номера — не голосовая
		}
		if _, dup := udpRows[m.ContainerPort]; !dup {
			udpRows[m.ContainerPort] = m.HostPort
		}
	}
	if _, found := udpRows[voiceChatContainerPort]; !found {
		return nil // строки голосового порта нет — намерения владельца нет
	}
	// Всё чтение и вся запись — через джейл (os.OpenRoot, jailfs.go): конфиг
	// лежит в /data владельца, куда его собственный jar пишет от игрового uid,
	// и подложенная там ссылка не должна уводить наш root-процесс наружу.
	// Отсутствующий data-dir — ошибка (applyVoiceChatConfig её логирует), а не
	// повод его пересоздать, как делал MkdirAll до джейла.
	j, err := openJail(dataDir)
	if err != nil {
		return err
	}
	defer j.close()
	paths, err := voiceChatConfigPaths(j)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		// Конфига нет: плагин либо не установлен, либо установлен и ещё ни разу
		// не грузился. Второй случай — это НОРМАЛЬНЫЙ путь клиента (поставил
		// плагин, открыл порт, нажал Restart), и раньше он тихо уходил ни с чем:
		// PreStart не находил файла, плагин создавал его сам с пустым voice_host,
		// и голос молчал до ВТОРОГО рестарта. Замерено на test-na 2026-08-29 —
		// путь был исправен целиком (jar, бинд, publish, DNAT, ufw), мёртв был
		// один ключ. Поэтому сеем файл заранее.
		return seedVoiceChatConfig(j, srv, udpRows)
	}
	var firstErr error
	for _, rel := range paths {
		if err := writeVoiceChatConfigFile(j, rel, srv, udpRows); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// voiceChatSeedLayout выбирает, в КАКУЮ раскладку сеять, когда конфига ещё нет
// ни в одной. Решает каталог, который itzg создаёт на первом бусте: plugins/ у
// Bukkit-семейства, mods/ у моддед. Это факт диска, а не имя ядра, — тем же
// принципом живёт voiceChatConfigPaths, и по той же причине: манифест модпака
// врёт про лоадер (класс copperridge, 2026-08-05).
//
// Ни того, ни другого каталога нет ⇒ сервер ещё ни разу не стартовал, решать
// не из чего; сеять наугад значит создать мёртвый файл в неверной раскладке.
//
// Каталог, чья ссылка уводит за пределы data-dir, — ошибка: сеять туда нельзя,
// а молча выбрать другую раскладку значило бы решать по подложенной ссылке.
func voiceChatSeedLayout(j *jail, srv store.Server) (string, bool, error) {
	for _, l := range []struct{ dir, rel string }{
		{"plugins", voiceChatPluginRelPath},
		{"mods", voiceChatModRelPath},
	} {
		st, err := j.root.Stat(l.dir)
		switch {
		case err == nil:
			if st.IsDir() {
				return l.rel, true, nil
			}
		case errors.Is(err, os.ErrNotExist):
		default:
			return "", false, err
		}
	}
	// Каталога ещё нет — сервер не бутился ни разу. Раскладку всё равно можно
	// назвать честно: ModUploadDir отвечает на ТОТ ЖЕ вопрос для пользовательских
	// jar-ов, и его ответ здесь не зависит от манифеста модпака — FABRIC, FORGE и
	// NEOFORGE делят ОДИН каталог config/, поэтому враньё манифеста про лоадер
	// (класс copperridge) меняет имя лоадера, но не раскладку. VANILLA и неизвестный
	// тип получают ok=false и остаются без сида: там плагин не загрузится вовсе.
	switch dir, ok := ModUploadDir(srv.Type); {
	case ok && dir == "plugins":
		return voiceChatPluginRelPath, true, nil
	case ok && dir == "mods":
		return voiceChatModRelPath, true, nil
	}
	return "", false, nil
}

// seedVoiceChatConfig создаёт МИНИМАЛЬНЫЙ voicechat-server.properties — только
// три ключа, которые по ADR-0070 наши. Остальные ~40 своих дефолтов SVC
// домержит при первой загрузке и перепишет файл; на этот же контракт уже
// опираются сид Geyser (bedrock.go) и perf-preset (preset.go). Писать файл
// полнее нельзя: мы заморозили бы апстримные дефолты, которых не отслеживаем.
//
// Значения берём из voiceChatWants — из того же места, что и починка живого
// файла. Считать их здесь второй раз означало бы завести два вычисления одного
// числа, а расходятся они молча.
func seedVoiceChatConfig(j *jail, srv store.Server, udpRows map[int]int) error {
	rel, ok, err := voiceChatSeedLayout(j, srv)
	if err != nil || !ok {
		return err
	}
	wants := voiceChatWants(nil, udpRows, srv)

	var b strings.Builder
	b.WriteString("#Seeded by TrueTick: these three keys are wired from the published voice port." + "\n")
	// Порядок фиксирован: map-итерация отдаёт ключи вразнобой, и сид, который
	// каждый раз выглядит иначе, шумит в диффах у клиента без всякой пользы.
	// bind_address пишем явно, хотя wants его на пустом источнике не несёт
	// (отсутствие = вайлдкард): в сиде он документирует, что ключ наш.
	for _, k := range []string{voiceKeyPort, voiceKeyBindAddress, voiceKeyVoiceHost} {
		b.WriteString(k + "=" + wants[k] + "\n")
	}

	// Каталоги отдаём владельцу data-dir ДО записи файла: control-plane и агент
	// бегут от root, а SVC перепишет конфиг из-под игрового uid. Root-owned
	// конфиг ронял бы загрузку плагина, и не самоизлечивался бы — itzg делает
	// recursive chown только когда верхний уровень ещё не игровой (класс
	// emberbay, 2026-07-21). Тот же приём, что в writeGeyserConfigSeed;
	// mkdirAllOwned отдаёт КАЖДЫЙ созданный каталог (и plugins/, который до
	// джейла оставался root-owned), а сам файл — атомарная запись джейла.
	owner := j.ownerOf(".")
	if err := j.mkdirAllOwned(path.Dir(rel), owner); err != nil {
		return err
	}
	return j.writeOwnedAtomic(rel, []byte(b.String()), 0o644, owner)
}

// writeVoiceChatConfigFile доводит один конфиг-файл rel (путь внутри джейла) до
// рабочего состояния. Каждый из (возможно двух) найденных файлов решается
// независимо: у одного могут быть верные значения (владелец уже поправил
// руками), у другого — нет, и трогать первый ради второго нельзя (см.
// doc-комментарий voiceChatConfigPaths).
func writeVoiceChatConfigFile(j *jail, rel string, srv store.Server, udpRows map[int]int) error {
	// Чтение джейла: ссылка наружу — отказ, FIFO — ошибка вместо вечного
	// ожидания писателя внутри PreStart, файл сверх лимита не тянется в память.
	src, err := j.readFile(rel)
	if err != nil {
		return err
	}
	wants := voiceChatWants(src, udpRows, srv)
	if len(wants) == 0 {
		return nil // всё уже рабочее: не трогаем чужой файл и не двигаем mtime
	}
	out := spliceProperties(src, wants)
	// Атомарная запись через temp-файл-в-той-же-директории + rename, с
	// переносом владения на исходного владельца пути (writeOwnedAtomic
	// джейла — тот же приём, что writeAcceptsTransfers и writePropertiesKey).
	// Truncate-на-месте (os.WriteFile по тому же пути) был бы СТРОГО хуже:
	// обрыв записи (ENOSPC, рестарт хоста посреди write) оставляет клиенту не 3
	// неправильных ключа, а пустой/битый файл из ~40 строк, ни одна из которых
	// не наша. rename без chown, в свою очередь, отдаёт файл root'у — тем же
	// классом, что уже дважды ронял старт плагина (2026-07-20
	// server.properties, 2026-07-21 emberbay). Имя temp-файла непредсказуемо:
	// прежнее «<файл>.tmp» арендатор мог подложить ссылкой и увести нашу запись
	// наружу (sec-01). Владелец наследуется от заменяемого файла:
	// voiceChatConfigPaths отдаёт только пути, которые уже существуют.
	return j.writeOwnedAtomic(rel, out, 0o644, j.ownerOf(rel))
}

// applyVoiceChatConfig — обёртка для EnsureCurrent: логирует и НЕ возвращает
// ошибку. Голос — аддон; writeNetworkConfig имеет право уронить старт (без
// проводки сети игрок не зайдёт вообще), а здесь отказ означает лишь молчащий
// голос. Уронить wake платящему серверу из-за конфига аддона — обмен худший.
func applyVoiceChatConfig(srv store.Server, dataDir string, extra []lifecycle.PortMapping) {
	if err := writeVoiceChatConfig(srv, dataDir, extra); err != nil {
		log.Printf("voicechat %s: config not wired (start continues): %v", srv.ID, err)
	}
}

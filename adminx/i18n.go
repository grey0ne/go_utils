package adminx

import (
	"fmt"
	"strings"
)

// The texts of the administration itself, by language (Admin.Lang; another language: Russian).
// The project's texts (the titles of its tables, fields, choices, actions, links, the messages of
// its *Error) go through Admin.T.
var messages = map[string]map[string]string{
	"ru": {
		"title": "Администрирование", "actions": "Действия", "search": "Поиск", "all": "все", "find": "Найти",
		"add": "Добавить", "found": "Найдено: %d", "on_site": "на сайте", "open_on_site": "Открыть на сайте",
		"no_rows": "Нет записей", "none": "Нет", "pages": "Страницы", "prev": "← Назад", "next": "Вперёд →",
		"page_of": "Страница %d из %d", "new_record": "новая запись", "nothing_found": "Ничего не найдено",
		"name_or_id": "название или id", "open": "открыть", "time_placeholder": "ГГГГ-ММ-ДД ЧЧ:ММ:СС (UTC)",
		"create": "Создать", "save": "Сохранить", "delete": "Удалить",
		"delete_confirm": "Удалить запись? Связанные с ней записи удалятся тоже.", "delete_short": "Удалить?",
		"all_n": "Все (%d)", "yes": "да", "no": "нет", "binary": "(двоичные данные)",
		"done.saved": "Сохранено.", "done.created": "Запись создана.", "done.deleted": "Запись удалена.", "done.done": "Готово.", "secret_once": "Скопируйте сейчас: больше это значение не будет показано.",
		"form_errors": "Исправьте ошибки в полях.", "bad_form": "Неверная форма.",
		"err.required": "Обязательное поле", "err.int": "Нужно целое число", "err.ref": "Нет такой записи", "err.number": "Нужно число",
		"err.time": "Нужны дата и время (ГГГГ-ММ-ДД ЧЧ:ММ, UTC)", "err.json": "Неверный JSON: %s", "err.choice": "Недопустимое значение",
		"db.unique": "Запись с такими значениями уже есть", "db.fk": "Связанная запись не найдена или на запись ссылаются другие",
		"db.check": "Значение не проходит проверку", "db.not_null": "Не заполнено обязательное поле", "db.data": "Неверное значение",
	},
	"en": {
		"title": "Administration", "actions": "Actions", "search": "Search", "all": "all", "find": "Find",
		"add": "Add", "found": "Found: %d", "on_site": "on the site", "open_on_site": "Open on the site",
		"no_rows": "No records", "none": "None", "pages": "Pages", "prev": "← Previous", "next": "Next →",
		"page_of": "Page %d of %d", "new_record": "new record", "nothing_found": "Nothing found",
		"name_or_id": "name or id", "open": "open", "time_placeholder": "YYYY-MM-DD HH:MM:SS (UTC)",
		"create": "Create", "save": "Save", "delete": "Delete",
		"delete_confirm": "Delete the record? The records related to it are deleted too.", "delete_short": "Delete?",
		"all_n": "All (%d)", "yes": "yes", "no": "no", "binary": "(binary data)",
		"done.saved": "Saved.", "done.created": "The record is created.", "done.deleted": "The record is deleted.", "done.done": "Done.", "secret_once": "Copy it now: it will not be shown again.",
		"form_errors": "Fix the errors of the fields.", "bad_form": "Invalid form.",
		"err.required": "Required", "err.int": "An integer is needed", "err.ref": "No such record", "err.number": "A number is needed",
		"err.time": "A date and time are needed (YYYY-MM-DD HH:MM, UTC)", "err.json": "Invalid JSON: %s", "err.choice": "Invalid value",
		"db.unique": "A record with these values exists already", "db.fk": "The related record is not found, or other records refer to this one",
		"db.check": "The value does not pass the check", "db.not_null": "A required field is empty", "db.data": "Invalid value",
	},
	"kk": {
		"title": "Әкімшілік", "actions": "Әрекеттер", "search": "Іздеу", "all": "барлығы", "find": "Табу",
		"add": "Қосу", "found": "Табылды: %d", "on_site": "сайтта", "open_on_site": "Сайтта ашу",
		"no_rows": "Жазбалар жоқ", "none": "Жоқ", "pages": "Беттер", "prev": "← Артқа", "next": "Алға →",
		"page_of": "%d-бет, барлығы %d", "new_record": "жаңа жазба", "nothing_found": "Ештеңе табылмады",
		"name_or_id": "атауы немесе id", "open": "ашу", "time_placeholder": "ЖЖЖЖ-АА-КК СС:ММ:СС (UTC)",
		"create": "Құру", "save": "Сақтау", "delete": "Жою",
		"delete_confirm": "Жазбаны жою керек пе? Оған байланысты жазбалар да жойылады.", "delete_short": "Жою керек пе?",
		"all_n": "Барлығы (%d)", "yes": "иә", "no": "жоқ", "binary": "(екілік деректер)",
		"done.saved": "Сақталды.", "done.created": "Жазба құрылды.", "done.deleted": "Жазба жойылды.", "done.done": "Дайын.", "secret_once": "Қазір көшіріп алыңыз: ол қайта көрсетілмейді.",
		"form_errors": "Өрістердегі қателерді түзетіңіз.", "bad_form": "Пішін қате.",
		"err.required": "Міндетті өріс", "err.int": "Бүтін сан керек", "err.ref": "Мұндай жазба жоқ", "err.number": "Сан керек",
		"err.time": "Күні мен уақыты керек (ЖЖЖЖ-АА-КК СС:ММ, UTC)", "err.json": "JSON қате: %s", "err.choice": "Жарамсыз мән",
		"db.unique": "Осындай мәндері бар жазба бар", "db.fk": "Байланысты жазба табылмады немесе бұл жазбаға басқалары сілтейді",
		"db.check": "Мән тексеруден өтпейді", "db.not_null": "Міндетті өріс толтырылмаған", "db.data": "Жарамсыз мән",
	},
}

// Languages are the languages of the administration's own texts.
func Languages() []string { return []string{"ru", "en", "kk"} }

// msg is a text of the administration in a language (fmt arguments for %d / %s).
func msg(lang, key string, args ...any) string {
	m, ok := messages[lang]
	if !ok {
		m = messages["ru"]
	}
	s, ok := m[key]
	if !ok {
		s = messages["ru"][key]
	}
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}

// fieldError is the text of an error of a field: a key of the catalog, with its argument after
// "\x00" (the parser of the forms knows no language).
func fieldError(lang, e string) string {
	if e == "" {
		return ""
	}
	key, arg, ok := strings.Cut(e, "\x00")
	if ok {
		return msg(lang, key, arg)
	}
	return msg(lang, key)
}

/**
 * Cashapp для Google Sheets: Apps Script (V8), привязанный к таблице.
 *
 * Меню «Cashapp» вызывает HTTP API gateway учебного проекта golang-study-ms:
 *   - бюджеты с листа «Бюджеты» уходят в POST /api/budgets;
 *   - транзакции с листа «Транзакции» уходят одним POST /api/transactions/bulk;
 *   - отчёт GET /api/reports/summary записывается на лист «Отчёт» (таблица, подсветка, диаграмма);
 *   - выгрузка GET /api/transactions/export.csv раскладывается на лист «Выгрузка».
 *
 * Адрес API хранится в свойствах документа (API_BASE_URL), access-токен - в свойствах пользователя
 * (у каждого пользователя таблицы свой вход). Пароль нигде не сохраняется.
 * Пошаговая инструкция - sheets/README.md.
 */

/** Имена листов. */
const SHEET = {
  budgets: 'Бюджеты',
  transactions: 'Транзакции',
  report: 'Отчёт',
  export: 'Выгрузка',
};

/** Ключи свойств скрипта. */
const PROP = {
  apiBase: 'API_BASE_URL', // DocumentProperties: общий для всех пользователей таблицы
  token: 'ACCESS_TOKEN', // UserProperties: у каждого свой
  tokenExpiresAt: 'ACCESS_TOKEN_EXPIRES_AT', // UserProperties: миллисекунды Unix
};

/** Сколько воркеров просить у POST /api/transactions/bulk (API допускает 1..32, по умолчанию 4). */
const BULK_WORKERS = 4;

/** Сколько элементов API принимает в одном пакете. */
const BULK_MAX_ITEMS = 1000;

/** Статус успешно отправленной строки. */
const STATUS_OK = 'OK';

/**
 * Колонки листов: ключ - внутреннее имя, значение - допустимые заголовки (без учёта регистра и пробелов по краям).
 * Английские заголовки нужны, чтобы лист можно было заполнить прямо из CSV-примеров (sheets/examples).
 */
const BUDGET_COLUMNS = {
  category: ['категория', 'category'],
  limit: ['лимит', 'limit'],
  status: ['статус', 'status'],
};

const TX_COLUMNS = {
  date: ['дата', 'date'],
  category: ['категория', 'category'],
  amount: ['сумма', 'amount'],
  description: ['описание', 'description'],
  status: ['статус', 'status'],
};

/** Раскладка листа «Отчёт». */
const REPORT = {
  fromCell: 'B1',
  toCell: 'B2',
  builtAtCell: 'B3',
  headerRow: 5,
  headers: ['Категория', 'Потрачено', 'Бюджет', '% бюджета'],
  chartTitle: 'Расходы по категориям',
};

/** Демо-данные (те же, что в sheets/examples/*.csv): сентябрь 2025. */
const DEMO_BUDGETS = [
  ['еда', 18000],
  ['жильё', 55000],
  ['здоровье', 6000],
  ['образование', 3000],
  ['развлечения', 6000],
  ['транспорт', 5000],
];

const DEMO_TRANSACTIONS = [
  ['2025-09-01', 'жильё', 35000, 'аренда квартиры за сентябрь'],
  ['2025-09-02', 'еда', 2350.5, 'продукты на неделю'],
  ['2025-09-03', 'транспорт', 1500, 'пополнение транспортной карты'],
  ['2025-09-05', 'еда', 890, 'обед в столовой'],
  ['2025-09-06', 'развлечения', 1200, 'кино, попкорн'],
  ['2025-09-07', 'здоровье', 1450, 'аптека: витамины'],
  ['2025-09-09', 'еда', 3120.4, 'продукты на неделю'],
  ['2025-09-10', 'жильё', 4870.25, 'коммунальные платежи'],
  ['2025-09-11', 'транспорт', 650, 'такси до вокзала'],
  ['2025-09-13', 'развлечения', 3500, 'концерт'],
  ['2025-09-14', 'подарки', 2500, 'подарок коллеге на день рождения'],
  ['2025-09-15', 'еда', 2780, 'продукты на неделю'],
  ['2025-09-17', 'здоровье', 2500, 'приём терапевта'],
  ['2025-09-18', 'еда', 1340, 'кафе с друзьями'],
  ['2025-09-19', 'транспорт', 420, 'каршеринг'],
  ['2025-09-20', 'развлечения', 2100, 'боулинг'],
  ['2025-09-21', 'еда', 3460.1, 'продукты на неделю'],
  ['2025-09-23', 'жильё', 650, 'домашний интернет'],
  ['2025-09-25', 'развлечения', 1590, 'подписки на музыку и кино'],
  ['2025-09-27', 'еда', 1980, 'доставка пиццы'],
  ['2025-09-28', 'транспорт', 300, 'автобус за город'],
  ['2025-09-29', 'еда', 1540, 'продукты'],
];

const DEMO_PERIOD = ['2025-09-01', '2025-09-30'];

/** Переводы известных текстов ошибок API (тексты API - на английском). */
const ERROR_TEXTS = {
  'budget exceeded': 'превышен бюджет категории',
  'amount must be positive': 'сумма должна быть больше нуля',
  'amount must be a number': 'сумма должна быть числом',
  'amount must be between 0.01 and 999999999999.99': 'сумма должна быть от 0.01 до 999999999999.99',
  'limit must be positive': 'лимит должен быть больше нуля',
  'limit must be between 0.01 and 999999999999.99': 'лимит должен быть от 0.01 до 999999999999.99',
  'category must not be empty': 'не указана категория',
  'date must be set': 'не указана дата',
  'date must be in YYYY-MM-DD format': 'дата должна быть в формате YYYY-MM-DD',
  'from must not be after to': 'дата «с» позже даты «по»',
  'user already exists': 'пользователь с таким email уже существует',
  'email must not be empty': 'не указан email',
  'email is invalid': 'email указан неверно',
  'password must be at least 8 characters': 'пароль должен быть не короче 8 символов',
  'password must be at most 72 bytes': 'пароль должен быть не длиннее 72 байт',
  'invalid email or password': 'неверный email или пароль',
  'internal error': 'внутренняя ошибка сервера',
  'internal server error': 'внутренняя ошибка сервера',
  'ledger message too large': 'ответ ledger слишком большой для одного сообщения gRPC',
  'request timeout': 'API не успело ответить (таймаут)',
  'not found': 'метод не найден',
  'method not allowed': 'метод не поддерживается',
  'ledger service unavailable': 'сервис учета (ledger) недоступен',
  'auth service unavailable': 'сервис авторизации недоступен',
  'missing or invalid token': 'нет токена или он недействителен',
  'failed to read request body': 'не удалось прочитать тело запроса',
  'request body must not be empty': 'тело запроса пустое',
  'request body too large': 'тело запроса слишком большое',
  'request body must be a JSON array of transactions': 'тело запроса должно быть JSON-массивом транзакций',
};

/** Переводы текстов ошибок с подставляемыми значениями: [шаблон, функция сборки перевода]. */
const ERROR_PATTERNS = [
  [/^(\w+) query parameter is required$/, function (m) { return 'не указан параметр запроса «' + m[1] + '»'; }],
  [/^(\w+) must be in YYYY-MM-DD format$/, function (m) { return 'параметр «' + m[1] + '» должен быть в формате YYYY-MM-DD'; }],
  [/^workers must be an integer between (\d+) and (\d+)$/, function (m) { return 'workers должно быть целым числом от ' + m[1] + ' до ' + m[2]; }],
  [/^too many transactions: at most (\d+) per request$/, function (m) { return 'слишком много транзакций: не больше ' + m[1] + ' за запрос'; }],
  [/^request body must contain a single (.+)$/, function (m) { return 'тело запроса должно содержать ровно один ' + m[1]; }],
  [/^invalid JSON: (.+)$/, function (m) { return 'некорректный JSON: ' + m[1]; }],
];

// ---------------------------------------------------------------------------
// Меню
// ---------------------------------------------------------------------------

/** Добавляет меню «Cashapp» при открытии таблицы. */
function onOpen() {
  SpreadsheetApp.getUi()
    .createMenu('Cashapp')
    .addItem('Настройки API', 'menuSettings')
    .addItem('Войти', 'menuLogin')
    .addItem('Зарегистрироваться', 'menuRegister')
    .addItem('Выйти', 'menuLogout')
    .addSeparator()
    .addItem('Создать листы-шаблоны', 'setupSheets')
    .addItem('Отправить бюджеты', 'menuSendBudgets')
    .addItem('Отправить транзакции', 'menuSendTransactions')
    .addItem('Построить отчёт', 'menuBuildReport')
    .addItem('Загрузить транзакции из API', 'menuExportTransactions')
    .addToUi();
}

/** Пункт меню «Настройки API». */
function menuSettings() {
  runAction_(configureApiBase_);
}

/** Пункт меню «Зарегистрироваться». */
function menuRegister() {
  runAction_(register_);
}

/** Пункт меню «Войти». */
function menuLogin() {
  runAction_(login_);
}

/** Пункт меню «Выйти»: удаляет сохранённый токен. */
function menuLogout() {
  runAction_(() => {
    clearToken_();
    toast_('Токен удалён. Чтобы продолжить, войдите снова.');
  });
}

/** Пункт меню «Отправить бюджеты». */
function menuSendBudgets() {
  runAction_(sendBudgets_);
}

/** Пункт меню «Отправить транзакции». */
function menuSendTransactions() {
  runAction_(sendTransactions_);
}

/** Пункт меню «Построить отчёт». */
function menuBuildReport() {
  runAction_(buildReport_);
}

/** Пункт меню «Загрузить транзакции из API». */
function menuExportTransactions() {
  runAction_(exportTransactions_);
}

/**
 * Выполняет действие меню и показывает любую ошибку понятным окном вместо стектрейса.
 * @param {function(): void} action
 */
function runAction_(action) {
  try {
    action();
  } catch (err) {
    console.error(err && err.stack ? err.stack : err);
    alert_(err && err.message ? err.message : String(err));
  }
}

// ---------------------------------------------------------------------------
// Настройки и вход
// ---------------------------------------------------------------------------

/** Спрашивает адрес API, сохраняет его без завершающего слэша и проверяет /ping. */
function configureApiBase_() {
  const ui = SpreadsheetApp.getUi();
  const current = PropertiesService.getDocumentProperties().getProperty(PROP.apiBase) || '';
  const answer = ui.prompt(
    'Адрес API',
    'Адрес gateway, доступный из интернета, например https://example.trycloudflare.com\n' +
      (current ? 'Сейчас: ' + current : 'Адрес ещё не задан.'),
    ui.ButtonSet.OK_CANCEL
  );
  if (answer.getSelectedButton() !== ui.Button.OK) return;

  const url = normalizeBaseUrl_(answer.getResponseText());
  if (!/^https?:\/\/[^\s/]+/i.test(url)) {
    throw new Error('Адрес должен начинаться с http:// или https://, например https://example.trycloudflare.com');
  }
  PropertiesService.getDocumentProperties().setProperty(PROP.apiBase, url);

  if (/^https?:\/\/(localhost|127\.|0\.0\.0\.0|\[::1\])/i.test(url)) {
    alert_(
      'Адрес сохранён, но серверы Google не видят localhost: запросы уйдут не на ваш компьютер.\n' +
        'Откройте gateway в интернет через туннель (cloudflared, ngrok) и укажите его адрес.'
    );
    return;
  }

  try {
    const pong = apiRequest_('get', '/ping', { auth: false });
    if (pong && pong.message === 'pong') {
      toast_('Адрес сохранён, API отвечает: ' + url);
    } else {
      alert_('Адрес сохранён, но /ping ответил неожиданно. Проверьте, что это адрес gateway.');
    }
  } catch (err) {
    alert_('Адрес сохранён, но проверка /ping не прошла:\n' + err.message);
  }
}

/** Регистрирует пользователя (POST /api/auth/register) и сразу входит под ним. */
function register_() {
  const email = promptText_('Регистрация', 'Email:');
  if (email === null) return;
  const password = promptText_('Регистрация', 'Пароль (не короче 8 символов).\nВнимание: окно не скрывает ввод.');
  if (password === null) return;

  const user = apiRequest_('post', '/api/auth/register', { auth: false, body: { email, password } });
  loginWith_(email, password);
  alert_('Пользователь ' + user.email + ' зарегистрирован, вход выполнен.');
}

/** Входит (POST /api/auth/login) и сохраняет access-токен в свойствах пользователя. */
function login_() {
  const email = promptText_('Вход', 'Email:');
  if (email === null) return;
  const password = promptText_('Вход', 'Пароль.\nВнимание: окно не скрывает ввод.');
  if (password === null) return;

  loginWith_(email, password);
  toast_('Вход выполнен: ' + email);
}

/**
 * Получает токен и сохраняет его. Пароль используется только в этом запросе.
 * @param {string} email
 * @param {string} password
 */
function loginWith_(email, password) {
  const resp = apiRequest_('post', '/api/auth/login', { auth: false, body: { email, password } });
  if (!resp || !resp.access_token) {
    throw new Error('API не вернуло access_token.');
  }
  // запас в минуту, чтобы не отправлять токен, который истечёт по дороге
  const ttlMs = Math.max(Number(resp.expires_in) || 0, 0) * 1000;
  const expiresAt = ttlMs > 0 ? Date.now() + ttlMs - 60 * 1000 : 0;
  PropertiesService.getUserProperties().setProperties({
    [PROP.token]: resp.access_token,
    [PROP.tokenExpiresAt]: String(expiresAt),
  });
}

/** Удаляет сохранённый токен. */
function clearToken_() {
  const props = PropertiesService.getUserProperties();
  props.deleteProperty(PROP.token);
  props.deleteProperty(PROP.tokenExpiresAt);
}

/**
 * Возвращает действующий токен или бросает ошибку с подсказкой войти.
 * @return {string}
 */
function getToken_() {
  const props = PropertiesService.getUserProperties();
  const token = props.getProperty(PROP.token);
  if (!token) {
    throw new Error('Вы не вошли. Выберите Cashapp → Войти (или Зарегистрироваться).');
  }
  const expiresAt = Number(props.getProperty(PROP.tokenExpiresAt)) || 0;
  if (expiresAt > 0 && Date.now() >= expiresAt) {
    clearToken_();
    throw new Error('Срок действия входа истёк, войдите заново: Cashapp → Войти.');
  }
  return token;
}

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

/**
 * Ошибка ответа API.
 */
class ApiError extends Error {
  /**
   * @param {string} message понятное сообщение для пользователя
   * @param {number} status HTTP-код
   * @param {Object|null} body разобранное JSON-тело ответа, если оно есть
   */
  constructor(message, status, body) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.body = body;
  }
}

/**
 * Адрес API из настроек документа.
 * @return {string}
 */
function getApiBase_() {
  const url = PropertiesService.getDocumentProperties().getProperty(PROP.apiBase);
  if (!url) {
    throw new Error('Не задан адрес API. Выберите Cashapp → Настройки API.');
  }
  return normalizeBaseUrl_(url);
}

/**
 * Убирает пробелы и завершающие слэши.
 * @param {string} url
 * @return {string}
 */
function normalizeBaseUrl_(url) {
  return String(url || '').trim().replace(/\/+$/, '');
}

/**
 * Запрос к API через UrlFetchApp.
 *
 * @param {string} method get | post
 * @param {string} path путь с ведущим слэшем и, при необходимости, query-строкой
 * @param {{auth?: boolean, body?: *, contentType?: string, raw?: boolean}=} options
 *   auth - отправлять ли Bearer-токен (по умолчанию да);
 *   body - объект (уйдёт как JSON) или строка (уйдёт как есть с contentType);
 *   raw - вернуть текст ответа без разбора JSON (для CSV).
 * @return {*} разобранный JSON или текст
 * @throws {ApiError} при коде ответа >= 400
 */
function apiRequest_(method, path, options) {
  const opts = options || {};
  const auth = opts.auth !== false;
  const url = getApiBase_() + path;

  // заголовок ngrok-skip-browser-warning убирает страницу-предупреждение бесплатного ngrok, остальным серверам он не мешает
  const headers = { 'ngrok-skip-browser-warning': 'true' };
  if (auth) {
    headers.Authorization = 'Bearer ' + getToken_();
  }
  const params = { method, headers, muteHttpExceptions: true, followRedirects: true };
  if (opts.body !== undefined) {
    const isText = typeof opts.body === 'string';
    params.contentType = opts.contentType || (isText ? 'text/plain; charset=utf-8' : 'application/json; charset=utf-8');
    params.payload = isText ? opts.body : JSON.stringify(opts.body);
  }

  let resp;
  try {
    resp = UrlFetchApp.fetch(url, params);
  } catch (err) {
    // сюда попадают ошибки DNS, соединения и лимитов UrlFetch: muteHttpExceptions их не глушит
    throw new Error('Не удалось связаться с API (' + url + '):\n' + err.message +
      '\nПроверьте адрес в Cashapp → Настройки API и что туннель запущен.');
  }

  const status = resp.getResponseCode();
  const text = resp.getContentText('UTF-8');
  const json = tryParseJson_(text);

  if (status >= 400) {
    if (status === 401 && auth) {
      clearToken_();
      throw new ApiError('Токен не принят (401): войдите заново через Cashapp → Войти.', status, json);
    }
    throw new ApiError(describeHttpError_(status, json, text), status, json);
  }
  if (opts.raw) {
    return text;
  }
  if (json === undefined) {
    throw new ApiError('API вернуло ответ ' + status + ' не в формате JSON. Проверьте адрес API: ' +
      text.slice(0, 200), status, null);
  }
  return json;
}

/**
 * Текст для пользователя по коду и телу ошибки.
 * @param {number} status
 * @param {*} json
 * @param {string} text
 * @return {string}
 */
function describeHttpError_(status, json, text) {
  if (status === 404) {
    // 404 разбираем до json.error: gateway отвечает {"error":"not found"}, и причина почти всегда в адресе
    return 'Ошибка API 404: метод не найден. Проверьте, что адрес API указывает на gateway, без лишнего пути ' +
      '(например, без /api или /swagger в конце): нужен только https://хост.';
  }
  const apiText = json && typeof json.error === 'string' ? json.error : '';
  if (apiText) {
    return 'Ошибка API ' + status + ': ' + humanizeError_(apiText);
  }
  switch (status) {
    case 502:
    case 503:
    case 530:
      return 'Ошибка ' + status + ': сервер или туннель недоступен. Проверьте, что стенд и туннель запущены.';
    default:
      return 'Ошибка API ' + status + ': ' + (text || '').slice(0, 200);
  }
}

/**
 * Переводит известный текст ошибки API, неизвестный оставляет как есть.
 * @param {string} message
 * @return {string}
 */
function humanizeError_(message) {
  const text = String(message || '').trim();
  if (ERROR_TEXTS[text]) return ERROR_TEXTS[text];
  for (let i = 0; i < ERROR_PATTERNS.length; i++) {
    const m = ERROR_PATTERNS[i][0].exec(text);
    if (m) return ERROR_PATTERNS[i][1](m);
  }
  return text;
}

/**
 * JSON.parse без исключения.
 * @param {string} text
 * @return {*} значение или undefined
 */
function tryParseJson_(text) {
  if (!text) return undefined;
  try {
    return JSON.parse(text);
  } catch (err) {
    return undefined;
  }
}

// ---------------------------------------------------------------------------
// Бюджеты
// ---------------------------------------------------------------------------

/** Отправляет каждую строку листа «Бюджеты» в POST /api/budgets и пишет результат в «Статус». */
function sendBudgets_() {
  getToken_(); // не начинаем, если вход не выполнен
  const sheet = requireSheet_(SHEET.budgets);
  const cols = findColumns_(sheet, BUDGET_COLUMNS, ['category', 'limit']);
  const rows = readDataRows_(sheet);
  if (rows.length === 0) {
    throw new Error('На листе «' + SHEET.budgets + '» нет строк с данными.');
  }

  const statuses = rows.map((row) => [cellStatus_(row, cols)]);
  let ok = 0;
  let failed = 0;
  toast_('Отправляю бюджеты…');

  rows.forEach((row, i) => {
    const category = String(row[cols.category - 1]).trim();
    const rawLimit = row[cols.limit - 1];
    if (category === '' && isBlank_(rawLimit)) {
      statuses[i][0] = '';
      return; // пустая строка
    }
    const limit = parseNumber_(rawLimit);
    if (limit === null) {
      statuses[i][0] = 'лимит должен быть числом';
      failed++;
      return;
    }
    try {
      apiRequest_('post', '/api/budgets', { body: { category, limit } });
      statuses[i][0] = STATUS_OK;
      ok++;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) throw err; // без токена дальше нет смысла
      statuses[i][0] = err instanceof ApiError && err.body && err.body.error ? humanizeError_(err.body.error) : err.message;
      failed++;
    }
  });

  writeStatuses_(sheet, cols.status, statuses);
  toast_('Бюджеты: принято ' + ok + ', ошибок ' + failed + '.');
}

// ---------------------------------------------------------------------------
// Транзакции
// ---------------------------------------------------------------------------

/**
 * Отправляет строки листа «Транзакции» без статуса OK одним POST /api/transactions/bulk
 * (пакетами по 1000) и по сводке (errors[].index) пишет в «Статус» OK или текст ошибки.
 */
function sendTransactions_() {
  getToken_();
  const ss = SpreadsheetApp.getActive();
  const tz = ss.getSpreadsheetTimeZone();
  const sheet = requireSheet_(SHEET.transactions);
  const cols = findColumns_(sheet, TX_COLUMNS, ['date', 'category', 'amount']);
  const rows = readDataRows_(sheet);
  if (rows.length === 0) {
    throw new Error('На листе «' + SHEET.transactions + '» нет строк с данными.');
  }

  const statuses = rows.map((row) => [cellStatus_(row, cols)]);
  const items = []; // тела транзакций для bulk
  const rowOf = []; // rowOf[k] - индекс строки (в rows) для items[k]
  let skipped = 0;

  rows.forEach((row, i) => {
    if (statuses[i][0] === STATUS_OK) {
      skipped++;
      return; // уже отправлена
    }
    const rawDate = row[cols.date - 1];
    const category = String(row[cols.category - 1]).trim();
    const rawAmount = row[cols.amount - 1];
    const description = cols.description ? String(row[cols.description - 1]).trim() : '';
    if (isBlank_(rawDate) && category === '' && isBlank_(rawAmount)) {
      statuses[i][0] = '';
      return; // пустая строка
    }
    const amount = parseNumber_(rawAmount);
    if (amount === null) {
      // строку с не-числом нельзя положить в JSON как number: API отклонило бы весь пакет
      statuses[i][0] = 'сумма должна быть числом';
      return;
    }
    items.push({ date: formatDate_(rawDate, tz), category, amount, description });
    rowOf.push(i);
  });

  if (items.length === 0) {
    writeStatuses_(sheet, cols.status, statuses);
    toast_('Нечего отправлять: все строки уже со статусом OK (' + skipped + ') или с ошибками в самой таблице.');
    return;
  }

  let accepted = 0;
  let rejected = 0;
  toast_('Отправляю транзакции: ' + items.length + '…');

  for (let start = 0; start < items.length; start += BULK_MAX_ITEMS) {
    const chunk = items.slice(start, start + BULK_MAX_ITEMS);
    let summary;
    let timedOut = false;
    try {
      summary = apiRequest_('post', '/api/transactions/bulk?workers=' + BULK_WORKERS, { body: chunk });
    } catch (err) {
      if (err instanceof ApiError && err.status === 504 && err.body && Array.isArray(err.body.errors)) {
        summary = err.body; // частичная сводка: часть строк могла быть принята
        timedOut = true;
      } else {
        writeStatuses_(sheet, cols.status, statuses);
        throw err;
      }
    }

    const errorByIndex = new Map(summary.errors.map((e) => [e.index, humanizeError_(e.error)]));
    chunk.forEach((_, k) => {
      const i = rowOf[start + k];
      if (errorByIndex.has(k)) {
        statuses[i][0] = errorByIndex.get(k);
      } else if (timedOut) {
        statuses[i][0] = 'таймаут: неизвестно, принята ли строка - проверьте «' + SHEET.export + '» перед повторной отправкой';
      } else {
        statuses[i][0] = STATUS_OK;
      }
    });
    accepted += summary.accepted;
    rejected += summary.rejected;
    if (timedOut) {
      writeStatuses_(sheet, cols.status, statuses);
      throw new Error('API не успело обработать пакет (504). Принято ' + summary.accepted +
        ', отклонено ' + summary.rejected + '. Загрузите транзакции из API, чтобы увидеть, что сохранилось.');
    }
  }

  writeStatuses_(sheet, cols.status, statuses);
  toast_('Транзакции: принято ' + accepted + ', отклонено ' + rejected +
    (skipped ? ', пропущено (уже OK) ' + skipped : '') + '.');
}

// ---------------------------------------------------------------------------
// Отчёт
// ---------------------------------------------------------------------------

/**
 * Строит отчёт за период из B1:B2 листа «Отчёт»: таблица, строка «Итого», подсветка процента бюджета
 * и столбчатая диаграмма (пересоздаётся при каждом запуске).
 */
function buildReport_() {
  const ss = SpreadsheetApp.getActive();
  const tz = ss.getSpreadsheetTimeZone();
  const sheet = ss.getSheetByName(SHEET.report) || createReportSheet_(ss);

  const from = formatDate_(sheet.getRange(REPORT.fromCell).getValue(), tz);
  const to = formatDate_(sheet.getRange(REPORT.toCell).getValue(), tz);
  if (!from || !to) {
    throw new Error('Укажите период на листе «' + SHEET.report + '»: дату «с» в ' + REPORT.fromCell +
      ' и дату «по» в ' + REPORT.toCell + ' (YYYY-MM-DD).');
  }

  toast_('Строю отчёт за ' + from + ' … ' + to + '…');
  const report = apiRequest_('get', '/api/reports/summary?from=' + encodeURIComponent(from) +
    '&to=' + encodeURIComponent(to));

  // очистка прошлого отчёта: таблица, правила подсветки и диаграммы этого листа
  const maxRows = Math.max(sheet.getMaxRows() - REPORT.headerRow + 1, 1);
  sheet.getRange(REPORT.headerRow, 1, maxRows, REPORT.headers.length).clear();
  sheet.setConditionalFormatRules([]);
  sheet.getCharts().forEach((chart) => sheet.removeChart(chart));

  const categories = Array.isArray(report.categories) ? report.categories : [];
  const hasBudget = (c) => typeof c.budget === 'number';
  const rows = categories.map((c) => [
    safeText_(c.category),
    c.total,
    hasBudget(c) ? c.budget : '—',
    hasBudget(c) ? c.percent_of_budget : '—',
  ]);
  const budgetSum = categories.filter(hasBudget).reduce((sum, c) => sum + c.budget, 0);
  rows.push(['Итого', report.total, budgetSum || '—', '']);

  const headerRange = sheet.getRange(REPORT.headerRow, 1, 1, REPORT.headers.length);
  headerRange.setValues([REPORT.headers]).setFontWeight('bold').setBackground('#e8eaed');

  const firstRow = REPORT.headerRow + 1;
  const dataRange = sheet.getRange(firstRow, 1, rows.length, REPORT.headers.length);
  dataRange.setValues(rows);
  sheet.getRange(firstRow, 2, rows.length, 2).setNumberFormat('#,##0.00');
  sheet.getRange(firstRow, 4, rows.length, 1).setNumberFormat('0.00"%"');
  sheet.getRange(firstRow, 2, rows.length, 3).setHorizontalAlignment('right');
  sheet.getRange(firstRow + rows.length - 1, 1, 1, REPORT.headers.length)
    .setFontWeight('bold')
    .setBorder(true, null, null, null, null, null);

  if (categories.length > 0) {
    const percentRange = sheet.getRange(firstRow, 4, categories.length, 1);
    sheet.setConditionalFormatRules([
      SpreadsheetApp.newConditionalFormatRule()
        .whenNumberGreaterThan(100)
        .setBackground('#f4c7c3')
        .setFontColor('#a50e0e')
        .setRanges([percentRange])
        .build(),
      SpreadsheetApp.newConditionalFormatRule()
        .whenNumberBetween(80, 100)
        .setBackground('#fce8b2')
        .setRanges([percentRange])
        .build(),
    ]);

    // диаграмма по категориям: заголовок + строки категорий, без «Итого»
    const chartRange = sheet.getRange(REPORT.headerRow, 1, categories.length + 1, 2);
    const chart = sheet.newChart()
      .setChartType(Charts.ChartType.COLUMN)
      .addRange(chartRange)
      .setNumHeaders(1)
      .setPosition(REPORT.headerRow, REPORT.headers.length + 2, 0, 0)
      .setOption('title', REPORT.chartTitle + ' (' + from + ' … ' + to + ')')
      .setOption('legend', { position: 'none' })
      .setOption('vAxis', { format: '#,##0' })
      .build();
    sheet.insertChart(chart);
  }

  sheet.getRange(REPORT.builtAtCell).setValue(new Date()).setNumberFormat('yyyy-mm-dd hh:mm:ss');
  // Подсказка в C1 длинная: без неё ширина колонки «Бюджет» подбирается по данным, затем подсказка возвращается.
  const hint = sheet.getRange('C1');
  const hintValue = hint.getValue();
  hint.clearContent();
  sheet.autoResizeColumns(1, REPORT.headers.length);
  if (hintValue !== '') hint.setValue(hintValue);
  toast_('Отчёт построен: ' + categories.length + ' категорий, всего ' + report.total + '.');
}

// ---------------------------------------------------------------------------
// Выгрузка
// ---------------------------------------------------------------------------

/** Загружает GET /api/transactions/export.csv на лист «Выгрузка» (лист перезаписывается). */
function exportTransactions_() {
  const ss = SpreadsheetApp.getActive();
  const csv = apiRequest_('get', '/api/transactions/export.csv', { raw: true }).replace(/^﻿/, '');
  const parsed = Utilities.parseCsv(csv).filter((r) => r.some((v) => v !== ''));
  if (parsed.length === 0) {
    throw new Error('API вернуло пустой CSV.');
  }

  const width = Math.max(...parsed.map((r) => r.length));
  const header = parsed[0].map((h) => String(h).trim().toLowerCase());
  const numeric = new Set(['id', 'amount']);
  const values = parsed.map((r, rowIdx) => {
    const row = r.concat(new Array(width - r.length).fill(''));
    if (rowIdx === 0) return row;
    return row.map((v, c) => {
      if (numeric.has(header[c]) && v !== '' && !isNaN(Number(v))) return Number(v);
      if (header[c] === 'date') return v; // ISO-дата одинаково распознаётся в любой локали таблицы
      return safeText_(v);
    });
  });

  let sheet = ss.getSheetByName(SHEET.export);
  if (!sheet) sheet = ss.insertSheet(SHEET.export);
  sheet.clear();
  sheet.getRange(1, 1, values.length, width).setValues(values);
  sheet.getRange(1, 1, 1, width).setFontWeight('bold').setBackground('#e8eaed');
  sheet.setFrozenRows(1);
  const dateCol = header.indexOf('date');
  if (dateCol >= 0 && values.length > 1) {
    sheet.getRange(2, dateCol + 1, values.length - 1, 1).setNumberFormat('yyyy-mm-dd');
  }
  const amountCol = header.indexOf('amount');
  if (amountCol >= 0 && values.length > 1) {
    sheet.getRange(2, amountCol + 1, values.length - 1, 1).setNumberFormat('#,##0.00');
  }
  sheet.autoResizeColumns(1, width);
  sheet.activate();
  toast_('Загружено транзакций: ' + (values.length - 1) + '.');
}

// ---------------------------------------------------------------------------
// Листы-шаблоны
// ---------------------------------------------------------------------------

/**
 * Создаёт листы «Бюджеты», «Транзакции» и «Отчёт» с заголовками и демо-данными (сентябрь 2025).
 * Существующие листы не трогает. Можно запускать из меню или из редактора Apps Script.
 */
function setupSheets() {
  const ss = SpreadsheetApp.getActive();
  const created = [];
  const skipped = [];

  if (ss.getSheetByName(SHEET.budgets)) {
    skipped.push(SHEET.budgets);
  } else {
    const sheet = ss.insertSheet(SHEET.budgets);
    const rows = DEMO_BUDGETS.map(([category, limit]) => [category, limit, '']);
    sheet.getRange(1, 1, 1, 3).setValues([['Категория', 'Лимит', 'Статус']]);
    sheet.getRange(2, 1, rows.length, 3).setValues(rows);
    sheet.getRange(2, 2, rows.length, 1).setNumberFormat('#,##0.00');
    styleHeader_(sheet, 3);
    created.push(SHEET.budgets);
  }

  if (ss.getSheetByName(SHEET.transactions)) {
    skipped.push(SHEET.transactions);
  } else {
    const sheet = ss.insertSheet(SHEET.transactions);
    const rows = DEMO_TRANSACTIONS.map((r) => r.concat(['']));
    sheet.getRange(1, 1, 1, 5).setValues([['Дата', 'Категория', 'Сумма', 'Описание', 'Статус']]);
    // формат ставится до записи: строка YYYY-MM-DD распознаётся как дата в любой локали
    sheet.getRange(2, 1, rows.length, 1).setNumberFormat('yyyy-mm-dd');
    sheet.getRange(2, 3, rows.length, 1).setNumberFormat('#,##0.00');
    sheet.getRange(2, 1, rows.length, 5).setValues(rows);
    styleHeader_(sheet, 5);
    created.push(SHEET.transactions);
  }

  if (ss.getSheetByName(SHEET.report)) {
    skipped.push(SHEET.report);
  } else {
    createReportSheet_(ss);
    created.push(SHEET.report);
  }

  toast_(
    (created.length ? 'Созданы листы: ' + created.join(', ') + '. ' : '') +
      (skipped.length ? 'Уже были: ' + skipped.join(', ') + '.' : '')
  );
}

/**
 * Создаёт лист «Отчёт» с полями периода (по умолчанию - демо-период).
 * @param {GoogleAppsScript.Spreadsheet.Spreadsheet} ss
 * @return {GoogleAppsScript.Spreadsheet.Sheet}
 */
function createReportSheet_(ss) {
  const sheet = ss.insertSheet(SHEET.report);
  sheet.getRange('A1:A3').setValues([['Период с'], ['по'], ['Построен']]).setFontWeight('bold');
  sheet.getRange('B1:B2').setNumberFormat('yyyy-mm-dd').setValues([[DEMO_PERIOD[0]], [DEMO_PERIOD[1]]]);
  sheet.getRange('C1').setValue('← период отчёта (YYYY-MM-DD), затем Cashapp → Построить отчёт').setFontColor('#5f6368');
  sheet.setColumnWidth(1, 140);
  return sheet;
}

/**
 * Оформляет строку заголовков и закрепляет её.
 * @param {GoogleAppsScript.Spreadsheet.Sheet} sheet
 * @param {number} width
 */
function styleHeader_(sheet, width) {
  sheet.getRange(1, 1, 1, width).setFontWeight('bold').setBackground('#e8eaed');
  sheet.setFrozenRows(1);
  sheet.autoResizeColumns(1, width);
}

// ---------------------------------------------------------------------------
// Работа с листами и значениями
// ---------------------------------------------------------------------------

/**
 * Лист по имени или понятная ошибка.
 * @param {string} name
 * @return {GoogleAppsScript.Spreadsheet.Sheet}
 */
function requireSheet_(name) {
  const sheet = SpreadsheetApp.getActive().getSheetByName(name);
  if (!sheet) {
    throw new Error('Нет листа «' + name + '». Выберите Cashapp → Создать листы-шаблоны или переименуйте лист.');
  }
  return sheet;
}

/**
 * Находит колонки по заголовкам первой строки. Колонку «Статус» добавляет, если её нет.
 * @param {GoogleAppsScript.Spreadsheet.Sheet} sheet
 * @param {Object<string, string[]>} spec ключ -> допустимые заголовки
 * @param {string[]} required обязательные ключи
 * @return {Object<string, number>} ключ -> номер колонки (с 1)
 */
function findColumns_(sheet, spec, required) {
  const lastCol = Math.max(sheet.getLastColumn(), 1);
  const header = sheet.getRange(1, 1, 1, lastCol).getValues()[0]
    .map((h) => String(h).trim().toLowerCase());
  const cols = {};
  Object.keys(spec).forEach((key) => {
    const idx = header.findIndex((h) => spec[key].includes(h));
    if (idx >= 0) cols[key] = idx + 1;
  });

  const missing = required.filter((key) => !cols[key]).map((key) => spec[key][0]);
  if (missing.length > 0) {
    throw new Error('На листе «' + sheet.getName() + '» нет колонок: ' + missing.join(', ') +
      '. Заголовки ищутся в первой строке.');
  }
  if (!cols.status) {
    cols.status = lastCol + 1;
    sheet.getRange(1, cols.status).setValue('Статус').setFontWeight('bold');
  }
  return cols;
}

/**
 * Значения строк данных (со второй строки до последней непустой).
 * @param {GoogleAppsScript.Spreadsheet.Sheet} sheet
 * @return {Array<Array<*>>}
 */
function readDataRows_(sheet) {
  const lastRow = sheet.getLastRow();
  const lastCol = sheet.getLastColumn();
  if (lastRow < 2 || lastCol < 1) return [];
  return sheet.getRange(2, 1, lastRow - 1, lastCol).getValues();
}

/**
 * Текущее значение «Статуса» строки.
 * @param {Array<*>} row
 * @param {Object<string, number>} cols
 * @return {string}
 */
function cellStatus_(row, cols) {
  const value = cols.status <= row.length ? row[cols.status - 1] : '';
  return String(value === undefined || value === null ? '' : value).trim();
}

/**
 * Записывает колонку статусов одной операцией и красит: OK - зелёным, ошибки - красным.
 * @param {GoogleAppsScript.Spreadsheet.Sheet} sheet
 * @param {number} col номер колонки «Статус»
 * @param {string[][]} statuses по одному значению на строку данных
 */
function writeStatuses_(sheet, col, statuses) {
  if (statuses.length === 0) return;
  const colors = statuses.map(([s]) => [s === STATUS_OK ? '#188038' : '#c5221f']);
  sheet.getRange(2, col, statuses.length, 1)
    .setNumberFormat('@')
    .setValues(statuses)
    .setFontColors(colors);
}

/**
 * Дата ячейки в формате YYYY-MM-DD. Значение-дата форматируется в часовом поясе таблицы,
 * строка возвращается как есть (без пробелов по краям) - её формат проверит API.
 * @param {*} value
 * @param {string} tz часовой пояс таблицы
 * @return {string}
 */
function formatDate_(value, tz) {
  if (Object.prototype.toString.call(value) === '[object Date]') {
    if (isNaN(value.getTime())) return '';
    return Utilities.formatDate(value, tz, 'yyyy-MM-dd');
  }
  return isBlank_(value) ? '' : String(value).trim();
}

/**
 * Число из ячейки: number как есть, строка вида "1 234,5" или "1234.5" - разбирается.
 * @param {*} value
 * @return {?number} число или null, если это не число
 */
function parseNumber_(value) {
  if (typeof value === 'number') return isFinite(value) ? value : null;
  const text = String(value === null || value === undefined ? '' : value)
    .replace(/[\s ]/g, '')
    .replace(',', '.');
  if (!/^[-+]?(\d+\.?\d*|\.\d+)$/.test(text)) return null;
  return Number(text);
}

/**
 * Пустое ли значение ячейки.
 * @param {*} value
 * @return {boolean}
 */
function isBlank_(value) {
  return value === '' || value === null || value === undefined;
}

/**
 * Защита от формул: строка, начинающаяся с =, +, - или @, записывается как текст.
 * @param {*} value
 * @return {*}
 */
function safeText_(value) {
  if (typeof value !== 'string') return value;
  return /^[=+\-@]/.test(value) ? "'" + value : value;
}

/**
 * Окно с сообщением; если интерфейс недоступен (запуск по триггеру), пишет в лог.
 * @param {string} message
 */
function alert_(message) {
  try {
    SpreadsheetApp.getUi().alert('Cashapp', message, SpreadsheetApp.getUi().ButtonSet.OK);
  } catch (err) {
    console.log(message);
  }
}

/**
 * Короткое уведомление в углу таблицы.
 * @param {string} message
 */
function toast_(message) {
  SpreadsheetApp.getActive().toast(message, 'Cashapp', 5);
}

/**
 * Спрашивает строку. Возвращает null при отмене или пустом вводе.
 * @param {string} title
 * @param {string} message
 * @return {?string}
 */
function promptText_(title, message) {
  const ui = SpreadsheetApp.getUi();
  const answer = ui.prompt(title, message, ui.ButtonSet.OK_CANCEL);
  if (answer.getSelectedButton() !== ui.Button.OK) return null;
  const text = answer.getResponseText().trim();
  return text === '' ? null : text;
}

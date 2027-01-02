# language: ru
Функция: Отказы подписки
  Подписка отказывает кодом и словами, по которым видно, что не так: клиенту,
  которого нет, формату, которого нет, юзеру, которому доступ закрыт
  (карточка subscription.md, «Отказы»; кодекс, правило 20).

  Предыстория:
    Допустим юзер "ivan"

  Структура сценария: запрос, который подписка не понимает, отказывает словами
    Тогда подписка "ivan" с запросом "<запрос>" отказывает: HTTP <код HTTP>, код "<код>", слова "<слова>"

    Примеры:
      | запрос                       | код HTTP | код                           | слова                                       |
      | /nope                        | 404      | UNKNOWN_CLIENT                | unknown client "nope" in the path           |
      | ?format=nope                 | 400      | UNKNOWN_FORMAT                | unknown subscription format "nope"          |
      | ?protocols=nope              | 400      | SUBSCRIPTION_PROTOCOL_UNKNOWN | unknown protocol "nope" in ?protocols=      |
      | ?format=plain&template=nope  | 400      | TEMPLATE_NOT_FOR_FORMAT       | the plain format takes no template          |
      | ?format=mihomo&template=nope | 404      | TEMPLATE_NOT_FOUND            | template named "nope"                       |
      | ?format=singbox&protocols=hysteria | 404 | SUBSCRIPTION_PROTOCOL_EMPTY  | hysteria                                    |
      | ?format=outline&node=nope    | 404      | SUBSCRIPTION_NODE_UNKNOWN     | has no shadowsocks server named "nope"      |

  Сценарий: ссылки, которой нет, подписка не знает
    Тогда подписка по токену, которого нет, отказывает: HTTP 404, код "NOT_FOUND", слова "Subscription not found"

  Сценарий: выключенный юзер получает отказ словами
    Когда юзер "ivan" выключен
    Тогда подписка "ivan" отказывает словами "Subscription is disabled" и причиной "DISABLED"

  Сценарий: отозванная ссылка получает отказ словами
    Когда ссылка юзера "ivan" отозвана
    Тогда подписка "ivan" отказывает словами "Subscription is revoked" и причиной "REVOKED"

  Сценарий: юзер с вышедшим сроком получает отказ словами
    Когда срок юзера "ivan" вышел
    Тогда подписка "ivan" отказывает словами "Subscription is expired" и причиной "EXPIRED"

  Сценарий: устройство сверх лимита получает отказ словами
    Допустим у юзера "ivan" лимит устройств 1
    И подписку "ivan" забрало устройство "phone"
    Тогда подписка "ivan" с устройства "laptop" отказывает: HTTP 403, код "HWID_LIMIT", слова "Device limit reached (1/1)"

  Сценарий: адрес, который перебирает ссылки, получает отказ словами
    Допустим юзеры "anna-1", "anna-2", "anna-3", "anna-4", "anna-5", "anna-6"
    Когда с одного адреса каждую из этих подписок запросили 20 раз
    Тогда следующий запрос подписки "ivan" с этого адреса отказывает: HTTP 429, код "RATE_LIMIT", слова "Too many requests from this IP"

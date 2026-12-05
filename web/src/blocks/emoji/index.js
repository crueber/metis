const RECENT_KEY = 'metis:recent-icons';
const RECENT_MAX = 18;
const DEFAULT_CAT = 'objects';

// Prioritized PKM catalog: Objects & Places first, People/Faces last.
// Format: [catId, catLabel, catTabIcon, "glyph Name;aliases|..."]
const RAW_CATALOG = [
  ['objects', 'Objects & Docs', '🗂️', [
    '📄 Page;document file sheet note',
    '📝 Memo;note write draft edit',
    '📃 Page with curl;scroll document contract',
    '📑 Bookmark tabs;index divider markers',
    '🗂️ Card index dividers;folder tabs organize',
    '📁 File folder;directory archive',
    '📂 Open file folder;directory browse',
    '🗃️ Card file box;archive cabinet storage',
    '🗄️ File cabinet;records drawer archive',
    '📋 Clipboard;checklist task plan',
    '📌 Pushpin;pin anchor sticky',
    '📍 Round pushpin;location marker pin',
    '📎 Paperclip;attach link clip',
    '🖇️ Linked paperclips;bundle attach',
    '📐 Triangular ruler;architecture geometry spec',
    '📏 Straight ruler;measure spec layout',
    '✂️ Scissors;cut trim snippet',
    '✒️ Black nib;pen ink write author',
    '🖊️ Pen;write sign note',
    '🖋️ Fountain pen;editorial essay',
    '🖍️ Crayon;sketch highlight color',
    '🖌️ Paintbrush;design art style',
    '✏️ Pencil;edit draft revise',
    '📓 Notebook;journal logbook diary',
    '📔 Notebook with decorative cover;journal',
    '📒 Ledger;accounting finance spreadsheet',
    '📕 Closed book;manual guide',
    '📗 Green book;handbook docs',
    '📘 Blue book;manual spec reference',
    '📙 Orange book;guidebook',
    '📚 Books;library knowledge wiki',
    '📖 Open book;reading manual guide',
    '🔖 Bookmark;save reference tag',
    '🏷️ Label;tag metadata category',
    '📰 Newspaper;press changelog bulletin',
    '🗞️ Rolled-up newspaper;digest newsletter',
    '📜 Scroll;charter decree manifesto',
    '🧾 Receipt;invoice expense ledger',
    '📊 Bar chart;analytics metrics kpi dashboard',
    '📈 Chart increasing;growth roadmap traction',
    '📉 Chart decreasing;burndown cost drop',
    '📅 Calendar;schedule date plan',
    '📆 Tear-off calendar;daily log agenda',
    '🗓️ Spiral calendar;schedule events',
    '📇 Card index;contacts rolodex directory',
    '🗃️ Archive box;vault',
    '💼 Briefcase;work business project career',
    '👜 Handbag;kit carry',
    '🎒 Backpack;field kit travel study',
    '🧳 Luggage;trip travel pack',
    '📦 Package;release deploy shipment box',
    '📫 Closed mailbox raised flag;inbox mail',
    '📬 Open mailbox raised flag;inbox',
    '📭 Open mailbox lowered flag;outbox',
    '📮 Postbox;mail send',
    '✉️ Envelope;letter message email',
    '📧 E-mail;message',
    '📨 Incoming envelope;inbox',
    '📩 Envelope with arrow;send export',
    '📤 Outbox tray;export publish upload',
    '📥 Inbox tray;intake triage capture',
    '📯 Postal horn;announcement alert',
    '📢 Loudspeaker;broadcast changelog announce',
    '📣 Megaphone;release campaign',
    '💻 Laptop;computer dev code workspace',
    '🖥️ Desktop computer;workstation server monitor',
    '🖨️ Printer;print export hardcopy',
    '⌨️ Keyboard;typing shortcuts cli',
    '🖱️ Computer mouse;ui click',
    '🖲️ Trackball;control input',
    '💾 Floppy disk;save snapshot backup',
    '💿 Optical disk;media archive image',
    '📀 DVD;media archive disc',
    '💽 Computer disk;storage minidisc',
    '📱 Mobile phone;device app mobile',
    '☎️ Telephone;call hotline support',
    '📞 Telephone receiver;call contact',
    '📟 Pager;oncall alert incident',
    '📠 Fax machine;legacy document',
    '🔋 Battery;power energy status',
    '🪫 Low battery;warning drain',
    '🔌 Electric plug;plugin integration connector',
    '💡 Light bulb;idea brainstorm insight tip',
    '🔦 Flashlight;search inspect debug',
    '🕯️ Candle;focus quiet vigil',
    '🪔 Diya lamp;lamp warm light',
    '🏮 Red paper lantern;lantern festival light',
    '🔦 Torch;explore',
    '🔬 Microscope;research analysis inspect science',
    '🔭 Telescope;vision strategy foresight astronomy',
    '🧪 Test tube;experiment lab prototype',
    '🧫 Petri dish;culture experiment bio lab',
    '🧬 DNA;architecture core schema biology',
    '⚗️ Alembic;distill chemistry transform',
    '🧲 Magnet;attract pull lead collection',
    '🧰 Toolbox;utilities toolkit admin ops',
    '🔧 Wrench;config settings fix tune',
    '🪛 Screwdriver;repair tweak adjust',
    '🔨 Hammer;build construct tool',
    '⚒️ Hammer and pick;forge mine craft',
    '🛠️ Hammer and wrench;build maintain tools',
    '⛏️ Pick;mine extract data',
    '🪚 Carpentry saw;cut split',
    '⚙️ Gear;settings engine system config',
    '🗜️ Clamp;compress pin lock',
    '⚖️ Balance scale;legal policy governance compare',
    '🔗 Link;url reference relation',
    '⛓️ Chains;dependency pipeline block',
    '🪜 Ladder;career roadmap steps climb',
    '🔒 Locked;private security encrypted auth',
    '🔓 Unlocked;open public access',
    '🔏 Locked with pen;signed privacy draft',
    '🔐 Locked with key;credentials secret vault',
    '🔑 Key;token secret access permission',
    '🗝️ Old key;legacy vault secret',
    '🛡️ Shield;security defense guardrail compliance',
    '🪪 Identification card;identity oidc profile',
    '💳 Credit card;billing finance budget',
    '💰 Money bag;budget revenue pricing',
    '🪙 Coin;token budget credit mint',
    '💵 Dollar banknote;finance budget currency',
    '🧭 Compass;navigation orientation roadmap guide',
    '⏱️ Stopwatch;benchmark timing performance sla',
    '⏲️ Timer clock;schedule cron pomodoro',
    '⏰ Alarm clock;reminder deadline alert',
    '🕰️ Mantelpiece clock;history schedule archive',
    '⌛ Hourglass done;deadline wait timeout',
    '⏳ Hourglass not done;pending queue progress',
    '📷 Camera;photo capture screenshot',
    '📸 Camera with flash;snapshot capture',
    '📹 Video camera;recording demo',
    '🎥 Movie camera;cinema film video',
    '📽️ Film projector;presentation slides demo',
    '🎞️ Film frames;media storyboard',
    '📺 Television;screen broadcast',
    '📻 Radio;channel stream broadcast',
    '🎙️ Studio microphone;podcast interview voice',
    '🎚️ Level slider;controls tuning mix',
    '🎛️ Control knobs;dashboard console telemetry',
    '🧭 Gyroscope;direction',
    '📡 Satellite antenna;sync telemetry remote host',
    '🔭 Observatory;monitor',
    '🪞 Mirror;reflection backup sync review',
    '🪟 Window;ui viewport frame',
    '🚪 Door;portal gateway entry exit',
    '🪑 Chair;seat meeting desk',
    '🛋️ Couch and lamp;lounge reading room',
    '🛏️ Bed;rest hotel sleep',
    '🛁 Bathtub;relax spa',
    '🧺 Basket;collection group inbox',
    '🧹 Broom;cleanup purge refactor tidy',
    '🧽 Sponge;wipe sanitize clean',
    '🪣 Bucket;storage s3 blob cache',
    '🧯 Fire extinguisher;incident hotfix emergency',
    '🛒 Shopping cart;procurement order inventory',
    '🛎️ Bellhop bell;concierge reception notify',
    '🧸 Teddy bear;comfort kids toy',
    '🎁 Wrapped gift;release bonus reward launch',
    '🎈 Balloon;celebration launch',
    '🎀 Ribbon;award milestone honor',
    '🏆 Trophy;goal achievement win milestone',
    '🏅 Sports medal;award honor badge',
    '💎 Gem stone;treasure highlight priority rare',
    '👑 Crown;owner admin governance sovereign',
    '🎩 Top hat;formal magic show',
    '🎓 Graduation cap;learning academy course study',
    '👓 Glasses;review inspect reading',
    '🕶️ Sunglasses;cool stealth',
    '🥽 Goggles;lab safety vr prototype',
    '🥼 Lab coat;research experiment science',
    '🦺 Safety vest;ops maintenance staging',
    '🥾 Hiking boot;trail expedition field',
    '☂️ Umbrella;protection coverage backup',
    '🧪 Vial;sample test',
    '🏺 Amphora;history museum artifact',
    '🥁 Drum;beat cadence rhythm',
    '🎹 Musical keyboard;piano compose synth',
    '🎸 Guitar;music band song',
    '🎺 Trumpet;announce herald',
    '🎻 Violin;orchestra strings music',
    '🪗 Accordion;collapse fold UI',
    '🪡 Sewing needle;patch stitch thread',
    '🧶 Yarn;thread topic',
    '🪢 Knot;bind tie link',
    '🧵 Spool of thread;conversation thread',
    '🪄 Magic wand;automation shortcut macro',
    '🔮 Crystal ball;forecast prediction vision',
    '🧿 Nazar amulet;ward protection',
  ].join('|')],

  ['places', 'Places & Travel', '🏛️', [
    '🏛️ Classical building;museum library court hall civic',
    '🏢 Office building;company hq workspace',
    '🏣 Japanese post office;postal mail station',
    '🏤 Post office;mail hub depot',
    '🏥 Hospital;health clinic medical',
    '🏦 Bank;vault treasury finance',
    '🏨 Hotel;lodging stay venue retreat',
    '🏩 Love hotel;motel',
    '🏪 Convenience store;shop pantry store',
    '🏫 School;campus academy education',
    '🏬 Department store;market mall retail',
    '🏭 Factory;build pipeline ci plant manufacturing',
    '🏯 Japanese castle;fortress citadel',
    '🏰 Castle;keep stronghold architecture home',
    '💒 Wedding;chapel venue ceremony',
    '🗼 Tokyo tower;landmark beacon radio',
    '🗽 Statue of liberty;monument city',
    '⛪ Church;chapel sanctuary',
    '🕌 Mosque;sanctuary dome',
    '🛕 Hindu temple;temple shrine',
    '🕍 Synagogue;temple hall',
    '⛩️ Shinto shrine;torii gate threshold',
    '🕋 Kaaba;sanctuary landmark',
    '⛲ Fountain;plaza courtyard garden',
    '⛺ Tent;camp field offsite retreat',
    '🏕️ Camping;outdoors camp site forest',
    '🏠 House;home domestic residence',
    '🏡 House with garden;home cottage villa',
    '🏘️ Houses;neighborhood village community',
    '🏚️ Derelict house;legacy deprecated ruins',
    '🏗️ Building construction;wip architecture scaffold roadmap',
    '🧱 Brick;foundation infrastructure wall schema',
    '🪨 Rock;bedrock foundation stability',
    '🪵 Wood;timber cabin lumber',
    '🛖 Hut;cabin shelter outpost',
    '🏙️ Cityscape;urban skyline downtown metro',
    '🌆 Cityscape at dusk;evening metro skyline',
    '🌇 Sunset;evening coast horizon',
    '🌃 Night with stars;nocturne skyline quiet',
    '🌉 Bridge at night;bridge connection gateway',
    '🌁 Foggy;bridge mist bay weather',
    '🗺️ World map;atlas geography travel plan',
    '🧭 Compass rose;wayfinding',
    '🌍 Globe showing Europe-Africa;world global earth',
    '🌎 Globe showing Americas;world earth hemisphere',
    '🌏 Globe showing Asia-Australia;world global earth',
    '🌐 Globe with meridians;web internet network domain',
    '🏔️ Snow-capped mountain;summit peak alpine goal',
    '⛰️ Mountain;peak ridge hike landmark',
    '🌋 Volcano;eruption hotspot',
    '🗻 Mount fuji;landmark peak mountain',
    '🏜️ Desert;dune arid sandbox canyon',
    '🏝️ Desert island;isolated sandbox oasis retreat',
    '🏖️ Beach with umbrella;coast vacation resort',
    '🏞️ National park;valley river canyon reserve',
    '🏟️ Stadium;arena conference venue summit',
    '🎡 Ferris wheel;carnival park landmark',
    '🎢 Roller coaster;thrill park rollercoaster',
    '🎠 Carousel horse;park showcase gallery',
    '🛣️ Motorway;highway infrastructure corridor route',
    '🛤️ Railway track;roadmap rails train pipeline',
    '🪧 Placard;signpost notice banner',
    '🚧 Construction;wip maintenance roadblock',
    '🚨 Police car light;incident alert siren beacon',
    '🚦 Vertical traffic light;status gate triage',
    '🚥 Horizontal traffic light;signal',
    '🛑 Stop sign;halt blocker stop',
    '⛽ Fuel pump;gas station energy refuel',
    '⚓ Anchor;port harbor stability bookmark',
    '🛟 Ring buoy;rescue support help safety',
    '⛵ Sailboat;sailing ocean voyage harbor',
    '🚤 Speedboat;fast transit',
    '🛳️ Passenger ship;cruise ferry sea travel',
    '⛴️ Ferry;crossing port transit',
    '🚢 Ship;freight vessel container deploy',
    '✈️ Airplane;flight trip airport travel',
    '🛩️ Small airplane;charter aviation',
    '🛫 Airplane departure;takeoff launch trip',
    '🛬 Airplane arrival;landing return trip',
    '🪂 Parachute;drop release deploy',
    '🚁 Helicopter;rescue survey',
    '🚀 Rocket;launch release space deploy milestone',
    '🛸 Flying saucer;ufo sci-fi experiment',
    '🛰️ Satellite;orbit telemetry relay network',
    '🚂 Locomotive;train engine steam railway',
    '🚆 Train;rail transit commute',
    '🚇 Metro;subway transit underground hub',
    '🚊 Tram;city rail streetcar',
    '🚝 Monorail;express shuttle',
    '🚞 Mountain railway;scenic route',
    '🚋 Tram car;transit',
    '🚌 Bus;shuttle commute route',
    '🚎 Trolleybus;transit',
    '🚐 Minibus;van team shuttle',
    '🚑 Ambulance;emergency paramedic triage',
    '🚒 Fire engine;hotfix response',
    '🚕 Taxi;cab city ride',
    '🚗 Automobile;car roadtrip commute',
    '🚙 Sport utility vehicle;roadtrip',
    '🚚 Delivery truck;shipping freight logistics',
    '🚛 Articulated lorry;cargo pipeline haul',
    '🚜 Tractor;farm field heavy',
    '🚲 Bicycle;bike cycling commute',
    '🛵 Motor scooter;city courier',
    '🏍️ Motorcycle;moto road',
    '🛶 Canoe;river lake paddle',
    '🎡 Observation wheel;landmark',
    '🗽 Liberty monument;landmark',
    '⛪ Cathedral hall;landmark',
    '🌅 Sunrise over mountains;dawn horizon morning',
    '🌄 Sunrise;morning start day',
    '🌌 Milky way;galaxy cosmos deep space',
    '🌤️ Sun behind small cloud;weather outdoors',
    '⛅ Sun behind cloud;partly cloudy weather',
    '🌧️ Cloud with rain;weather storm rain',
    '⛈️ Cloud with lightning and rain;storm incident',
    '🌩️ Cloud with lightning;thunderstorm weather',
    '🌨️ Cloud with snow;winter weather',
    '🌪️ Tornado;chaos incident storm',
    '🌬️ Wind face;breeze weather',
    '🌈 Rainbow;bridge spectrum color arc',
    '⛩️ Gate;portal shrine architecture',
    '🏰 Stronghold;fortress keep',
    '🛣️ Highway route;travel',
  ].join('|')],

  ['nature', 'Nature & Botanicals', '🌿', [
    '🌿 Herb;botanical leaf tea plant green',
    '🌱 Seedling;sprout start new growth onboarding',
    '🪴 Potted plant;office flora desk',
    '🌲 Evergreen tree;pine forest cedar wood',
    '🌳 Deciduous tree;oak woods park',
    '🌴 Palm tree;tropical island coast',
    '🌵 Cactus;desert resilient dry',
    '🌾 Sheaf of rice;harvest grain farm',
    '☘️ Shamrock;clover flora luck',
    '🍀 Four leaf clover;luck charm flora',
    '🍁 Maple leaf;autumn fall foliage',
    '🍂 Fallen leaf;autumn archive seasonal',
    '🍃 Leaf fluttering in wind;breeze fresh',
    '🪷 Lotus;zen calm meditation pond',
    '🌺 Hibiscus;flower garden tropical',
    '🌸 Cherry blossom;spring sakura bloom',
    '🌼 Blossom;flower bloom',
    '🌻 Sunflower;bright sun garden',
    '🌷 Tulip;spring garden flower',
    '🌹 Rose;flower classic',
    '🥀 Wilted flower;deprecated stale archive',
    '💐 Bouquet;floral celebration thanks',
    '🍄 Mushroom;mycelium fungi forest network',
    '🪵 Log;timber fire hearth',
    '🪨 Stone;mineral geology',
    '🔥 Fire;hot trending sprint urgent spark',
    '💧 Droplet;water ink rain hydration',
    '🌊 Water wave;ocean flow momentum sea',
    '❄️ Snowflake;cold freeze frost winter cache',
    '☀️ Sun;bright day energy clear',
    '🌙 Crescent moon;night sleep dark theme',
    '🌕 Full moon;lunar cycle night',
    '🌑 New moon;dark phase void',
    '⭐ Star;favorite highlight featured',
    '🌟 Glowing star;excellence spotlight favorite',
    '✨ Sparkles;polish clean magic new',
    '☄️ Comet;velocity meteor space',
    '🪐 Ringed planet;saturn cosmos universe',
    '🦉 Owl;wisdom night owl learning library',
    '🦊 Fox;clever agile wildlife',
    '🐺 Wolf;pack hound wildlife',
    '🐻 Bear;forest wildlife',
    '🦁 Lion;pride courage',
    '🦅 Eagle;vision perspective soar',
    '🕊️ Dove;peace release calm',
    '🐦 Bird;note chirp swift',
    '🦢 Swan;lake grace quiet',
    '🦆 Duck;pond debug rubber duck',
    '🐝 Honeybee;hive swarm worker hive',
    '🦋 Butterfly;transform migration release',
    '🐞 Lady beetle;bug qa issue',
    '🐛 Bug;defect issue debug software',
    '🐜 Ant;worker trail colony',
    '🐢 Turtle;steady slow reliable shell',
    '🐙 Octopus;distributed hub git tentacles',
    '🐳 Spouting whale;docker container ocean',
    '🐋 Whale;deep ocean marine',
    '🐬 Dolphin;marine smart agile',
    '🦈 Shark;ocean apex',
    '🐚 Spiral shell;fossil archive conch',
    '🪸 Coral;reef ecosystem',
    '🪶 Feather;lightweight draft write ink',
    '🐾 Paw prints;trail trace audit path',
    '🌾 Grain harvest;yield',
    '🫧 Bubbles;clean effervescent',
    '🌫️ Fog;mist obscure haze',
    '🌋 Lava peak;heat',
    '🌱 Sproutling;incubate seed',
    '🌵 Desert flora;succulent',
  ].join('|')],

  ['symbols', 'Symbols & Status', '⚡', [
    '⚡ High voltage;fast bolt energy quick trigger',
    '✅ Check mark button;done complete verified pass',
    '☑️ Check box with check;todo task checked',
    '✔️ Check mark;ok pass approve',
    '❌ Cross mark;fail error reject cancel',
    '❎ Cross mark button;close no',
    '⚠️ Warning;caution alert risk notice',
    '🚨 Beacon alert;critical incident',
    '⛔ No entry;blocked denied restricted',
    '🚫 Prohibited;disabled forbidden off',
    '🛑 Stop octagon;halt freeze',
    '❓ Question mark;faq help unknown q&a',
    '❔ White question mark;ask clarify',
    '❗ Exclamation mark;important urgent highlight',
    '‼️ Double exclamation;critical priority',
    '⁉️ Exclamation question;review audit',
    'ℹ️ Information;info docs reference about',
    '🆕 New button;new fresh launch',
    '🆙 Up button;upgrade level up',
    '🆗 OK button;approved ready',
    '🆘 SOS button;help urgent support',
    '🆔 ID button;identity badge uuid',
    '🆚 VS button;compare versus diff',
    '🔴 Red circle;urgent blocker p0 stop',
    '🟠 Orange circle;high warning p1',
    '🟡 Yellow circle;in progress pending pause',
    '🟢 Green circle;healthy ready active online pass',
    '🔵 Blue circle;info draft spec planned',
    '🟣 Purple circle;design experiment staging',
    '🟤 Brown circle;ground archive',
    '⚫ Black circle;closed dark off',
    '⚪ White circle;blank neutral clear',
    '🟥 Red square;priority critical',
    '🟧 Orange square;priority high',
    '🟨 Yellow square;priority medium',
    '🟩 Green square;done live pass',
    '🟦 Blue square;docs reference',
    '🟪 Purple square;spec creative',
    '🔶 Large orange diamond;milestone marker',
    '🔷 Large blue diamond;decision key item',
    '🔸 Small orange diamond;bullet point',
    '🔹 Small blue diamond;subpoint detail',
    '🔺 Red triangle pointed up;increase top peak',
    '🔻 Red triangle pointed down;drop decrease',
    '➕ Plus;add create insert',
    '➖ Minus;remove subtract collapse',
    '✖️ Multiply;close math',
    '➗ Divide;split math',
    '♾️ Infinity;loop forever continuous',
    '♻️ Recycling symbol;reuse refactor circular',
    '🔄 Counterclockwise arrows button;sync refresh reload',
    '🔁 Repeat button;loop recurring cron',
    '🔂 Repeat single button;pin cycle',
    '🔀 Shuffle tracks button;random mix',
    '▶️ Play button;start run demo',
    '⏸️ Pause button;hold wait',
    '⏹️ Stop button;end halt',
    '⏺️ Record button;capture log',
    '⏭️ Next track button;next skip advance',
    '⏮️ Last track button;previous back rewind',
    '⬆️ Up arrow;top ascend prioritize',
    '↗️ Up-right arrow;external growth launch',
    '➡️ Right arrow;next flow proceed',
    '↘️ Down-right arrow;drilldown',
    '⬇️ Down arrow;download export lower',
    '↙️ Down-left arrow;return inbound',
    '⬅️ Left arrow;back previous',
    '↖️ Up-left arrow;home parent up',
    '↕️ Up-down arrow;sort reorder vertical',
    '↔️ Left-right arrow;sync bidirectional diff',
    '↩️ Right arrow curving left;reply undo return',
    '↪️ Left arrow curving right;forward redirect',
    '🔔 Bell;notification watch subscribe alert',
    '🔕 Bell with slash;mute quiet silent',
    '🔖 Tag marker;save bookmark',
    '🏴 Black flag;checkpoint milestone',
    '🏳️ White flag;surrender neutral reset',
    '🚩 Triangular flag;issue flag bookmark warning',
    '🏁 Checkered flag;finish complete ship milestone',
    '©️ Copyright;license legal notice',
    '®️ Registered;trademark brand',
    '™️ Trade mark;brand product',
    '#️⃣ Keycap number sign;tag hash channel',
    '*️⃣ Keycap asterisk;note footnote wildcard',
    '0️⃣ Keycap digit zero;number index',
    '1️⃣ Keycap digit one;priority step first',
    '2️⃣ Keycap digit two;step second',
    '3️⃣ Keycap digit three;step third',
    '🎵 Musical note;audio track tone',
    '🎶 Musical notes;playlist soundtrack',
    '⚛️ Atom symbol;science react physics core',
    '☯️ Yin yang;balance harmony',
    '☸️ Wheel of dharma;cluster kubernetes helm',
    '☮️ Peace symbol;calm',
    '✡️ Star of david;star heritage',
    '✴️ Eight-pointed star;highlight badge',
    '✳️ Eight-spoked asterisk;spark note',
    '❇️ Sparkle;feature polish',
    '💠 Diamond with a dot;gem quality',
    '⭕ Hollow red circle;ring focus target',
    '💢 Anger symbol;friction bug',
    '💬 Speech balloon;comment thread discussion chat',
    '💭 Thought balloon;idea brainstorm reflection',
    '🗨️ Left speech bubble;quote comment',
    '🗯️ Right anger bubble;callout critique',
    '👁️ Eye;visibility watch inspect view',
  ].join('|')],

  ['activities', 'Activities & Craft', '🎯', [
    '🎯 Bullseye;goal target objective okr metric',
    '♟️ Chess pawn;strategy plan tactic move',
    '🎲 Game die;random probability sandbox',
    '🧩 Puzzle piece;plugin module integration extension',
    '🎨 Artist palette;theme skin design color style',
    '🧵 Thread;craft',
    '🎭 Performing arts;theater drama script story',
    '🎪 Circus tent;event showcase',
    '🎟️ Admission tickets;event pass workshop',
    '🎫 Ticket;support issue pass voucher',
    '🏆 Champion cup;goal win',
    '🥇 1st place medal;gold winner top',
    '🥈 2nd place medal;silver runner-up',
    '🥉 3rd place medal;bronze',
    '🎗️ Reminder ribbon;awareness support',
    '🎉 Party popper;celebrate release launch shipped',
    '🎊 Confetti ball;launch milestone',
    '🎆 Fireworks;celebration summit',
    '🎇 Sparkler;celebrate spark',
    '🎮 Video game;play prototype controller',
    '🕹️ Joystick;arcade control demo',
    '🪁 Kite;fly wind outdoors',
    '🪀 Yo-yo;back and forth',
    '🎰 Slot machine;chance',
    '🎳 Bowling;strike game',
    '🏀 Basketball;sport team hoop',
    '⚽ Soccer ball;sport match team',
    '⚾ Baseball;sport innings',
    '🥎 Softball;sport field',
    '🎾 Tennis;rally court sport',
    '🏐 Volleyball;team sport',
    '🏈 American football;playbook huddle',
    '🏉 Rugby football;scrum sprint',
    '🏓 Ping pong;back and forth rally',
    '🏸 Badminton;rally shuttle',
    '🏒 Ice hockey;rink sport',
    '⛳ Flag in hole;golf course green milestone',
    '🏹 Bow and arrow;aim focus target',
    '🎣 Fishing pole;catch query hook',
    '🤿 Diving mask;deep dive explore ocean',
    '🥊 Boxing glove;sparring debate',
    '🥋 Martial arts uniform;discipline kata',
    '⛸️ Ice skate;winter glide',
    '⛷️ Skier;alpine snow trail',
    '🏂 Snowboarder;mountain ridge',
    '🧗 Person climbing;mountaineering challenge',
    '🚴 Person biking;cycling route endurance',
    '🏄 Person surfing;wave ride flow',
    '🚣 Person rowing boat;crew team cadence',
    '🏊 Person swimming;lap endurance',
    '🧘 Person in lotus position;focus calm mindful',
    '🏃 Person running;sprint pace marathon',
    '🚶 Person walking;stroll break walk',
    '💃 Woman dancing;celebrate',
    '🕺 Man dancing;celebrate',
    '🎨 Sketch studio;canvas',
  ].join('|')],

  ['food', 'Food & Drink', '☕', [
    '☕ Hot beverage;coffee cafe espresso break morning',
    '🍵 Teacup without handle;tea matcha green zen',
    '🫖 Teapot;tea brew steep',
    '🧃 Beverage box;juice snack',
    '🥤 Cup with straw;soda cold drink',
    '🧋 Bubble tea;boba cafe',
    '🧉 Mate;yerba brew focus',
    '🍺 Beer mug;social pub meetup',
    '🍻 Clinking beer mugs;cheers celebration retro',
    '🥂 Clinking glasses;toast celebration launch',
    '🍷 Wine glass;dinner cellar',
    '🍸 Cocktail glass;social lounge',
    '🥃 Tumbler glass;whiskey bar',
    '🧊 Ice;chill cube cool',
    '🍎 Red apple;fruit knowledge snack harvest',
    '🍏 Green apple;fruit crisp',
    '🍐 Pear;fruit orchard',
    '🍊 Tangerine;citrus orange',
    '🍋 Lemon;citrus sour fresh',
    '🍌 Banana;fruit snack',
    '🍉 Watermelon;summer fruit',
    '🍇 Grapes;vineyard harvest',
    '🍓 Strawberry;berry summer garden',
    '🫐 Blueberries;berry fruit',
    '🍒 Cherries;fruit orchard',
    '🍑 Peach;fruit summer',
    '🥭 Mango;tropical fruit',
    '🍍 Pineapple;tropical fruit',
    '🥥 Coconut;island tropical',
    '🥑 Avocado;fresh brunch',
    '🍅 Tomato;pomodoro timer garden',
    '🥕 Carrot;garden root',
    '🌽 Ear of corn;harvest farm',
    '🌶️ Hot pepper;spicy alert',
    '🧄 Garlic;kitchen spice herb',
    '🧅 Onion;layers architecture kitchen',
    '🥔 Potato;kitchen farm',
    '🍄 Brown mushroom;cooking fungi',
    '🥐 Croissant;bakery morning cafe breakfast',
    '🍞 Bread;bakery loaf kitchen',
    '🥖 Baguette bread;bakery french',
    '🥨 Pretzel;knot bakery snack',
    '🧀 Cheese wedge;deli pairing',
    '🍳 Cooking;breakfast skillet kitchen',
    '🥞 Pancakes;breakfast brunch',
    '🧇 Waffle;grid breakfast',
    '🥯 Bagel;breakfast morning',
    '🥪 Sandwich;lunch picnic',
    '🌮 Taco;tuesday dinner',
    '🌯 Burrito;wrap lunch',
    '🥗 Green salad;fresh lunch',
    '🍲 Pot of food;stew recipe kitchen',
    '🥣 Bowl with spoon;soup cereal',
    '🍜 Steaming bowl;ramen noodles broth',
    '🍝 Spaghetti;pasta dinner recipe',
    '🍛 Curry rice;dinner spice recipe',
    '🍣 Sushi;japanese dinner craft',
    '🍱 Bento box;organized meal compartments',
    '🍕 Pizza;slice team dinner party',
    '🍔 Hamburger;diner burger',
    '🍟 French fries;diner snack',
    '🎂 Birthday cake;celebration anniversary',
    '🍰 Shortcake;dessert cake slice',
    '🧁 Cupcake;bakery sweet',
    '🍩 Doughnut;coffee break cafe',
    '🍪 Cookie;browser cache snack recipe',
    '🍫 Chocolate bar;sweet break',
    '🍯 Honey pot;golden hive store',
    '🧂 Salt;seasoning pantry',
    '🧈 Butter;baking pantry',
    '🥫 Canned food;pantry rations archive',
  ].join('|')],

  ['people', 'People & Faces', '🙂', [
    '🙂 Slightly smiling face;happy friendly polite',
    '😊 Smiling face with smiling eyes;warm glad',
    '😀 Grinning face;cheerful happy',
    '😃 Grinning face with big eyes;excited',
    '😄 Grinning face with smiling eyes;joy',
    '😁 Beaming face;excited proud',
    '😉 Winking face;playful hint',
    '😌 Relieved face;calm steady',
    '🥰 Smiling face with hearts;love appreciate',
    '🤩 Star-struck;impressed wow launch',
    '🤔 Thinking face;ponder question review wonder',
    '🧐 Face with monocle;inspect audit scrutinize',
    '🤓 Nerd face;geek dev study code research',
    '😎 Smiling face with sunglasses;cool smooth',
    '🥳 Partying face;celebrate launch congrats',
    '🤨 Face with raised eyebrow;skeptical check',
    '😐 Neutral face;plain ok',
    '😑 Expressionless face;flat deadpan',
    '🤐 Zipper-mouth face;secret quiet confidential',
    '😴 Sleeping face;idle away standby',
    '🤯 Exploding head;mind blown wow breakthrough',
    '😬 Grimacing face;awkward edge case',
    '😅 Grinning face with sweat;whew close call',
    '😂 Face with tears of joy;funny laugh',
    '🫡 Saluting face;respect ack aye',
    '🫠 Melting face;overload',
    '🫶 Heart hands;thanks community',
    '👍 Thumbs up;approve +1 lgtm yes',
    '👎 Thumbs down;disapprove no -1',
    '👏 Clapping hands;applause congrats bravo',
    '🙌 Raising hands;celebrate success hurray',
    '🤝 Handshake;agreement deal partner contract',
    '🙏 Folded hands;please thanks request',
    '✍️ Writing hand;author edit notes signature',
    '☝️ Index pointing up;note emphasis attention',
    '👉 Backhand index pointing right;link next reference',
    '👇 Backhand index pointing down;below details',
    '✋ Raised hand;stop hold pause volunteer',
    '👋 Waving hand;hello welcome onboarding intro',
    '💪 Flexed biceps;strength resilience effort',
    '🧠 Brain;knowledge memory cognition pkms think',
    '👀 Eyes;looking watching review triage',
    '👤 Bust in silhouette;user person profile member',
    '👥 Busts in silhouette;team group members community',
    '🧑‍💻 Technologist;developer engineer coder dev',
    '🧑‍🔬 Scientist;research lab experiment',
    '🧑‍🏫 Teacher;mentor instructor guide onboarding',
    '🧑‍🎨 Artist;designer creative uiux',
    '🧑‍🚀 Astronaut;explorer pioneer space',
    '🕵️ Detective;investigate debug trace search',
    '🧑‍🔧 Mechanic;ops maintenance fix',
    '🧑‍💼 Office worker;manager coordinator lead',
    '🧑‍🌾 Farmer;steward cultivate garden',
    '🧑‍🍳 Cook;recipe chef kitchen',
    '👷 Construction worker;builder infrastructure',
    '🦸 Superhero;champion hero',
    '🧙 Mage;wizard senior expert',
    '🗣️ Speaking head;speech discussion standup',
    '🫂 People hugging;support care',
  ].join('|')],
];

let parsedCatalog = null;
const emojiByGlyph = new Map();

function getCatalog() {
  if (parsedCatalog) return parsedCatalog;
  parsedCatalog = RAW_CATALOG.map(([id, label, icon, raw], catOrder) => {
    const items = raw.split('|').filter(Boolean).map((entry) => {
      const sp = entry.indexOf(' ');
      const e = sp > 0 ? entry.slice(0, sp) : entry;
      const rest = sp > 0 ? entry.slice(sp + 1) : '';
      const semi = rest.indexOf(';');
      const name = (semi >= 0 ? rest.slice(0, semi) : rest).trim() || e;
      const aliases = semi >= 0 ? rest.slice(semi + 1).trim() : '';
      const search = `${name} ${aliases} ${label}`.toLowerCase();
      const item = { e, name, catId: id, catLabel: label, catOrder, search, nameLower: name.toLowerCase() };
      if (!emojiByGlyph.has(e)) emojiByGlyph.set(e, item);
      return item;
    });
    return { id, label, icon, catOrder, items };
  });
  return parsedCatalog;
}

function readRecents() {
  try {
    const raw = localStorage.getItem(RECENT_KEY);
    if (!raw) return [];
    const arr = JSON.parse(raw);
    return Array.isArray(arr) ? arr.filter((x) => typeof x === 'string' && x.trim() !== '').slice(0, RECENT_MAX) : [];
  } catch {
    return [];
  }
}

function pushRecent(icon) {
  if (!icon) return;
  try {
    const next = [icon, ...readRecents().filter((x) => x !== icon)].slice(0, RECENT_MAX);
    localStorage.setItem(RECENT_KEY, JSON.stringify(next));
  } catch {}
}

function makeSidebarDefaultSVG() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '12');
  svg.setAttribute('height', '12');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.4');
  svg.setAttribute('aria-hidden', 'true');
  const p1 = document.createElementNS(ns, 'path');
  p1.setAttribute('d', 'M4 2.5h6l2.5 2.5v8.5h-8.5z');
  const p2 = document.createElementNS(ns, 'path');
  p2.setAttribute('d', 'M9.5 2.5v3h3');
  svg.append(p1, p2);
  return svg;
}

function makeButtonDefaultSVG() {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('width', '13');
  svg.setAttribute('height', '13');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '1.45');
  svg.setAttribute('aria-hidden', 'true');
  const p1 = document.createElementNS(ns, 'path');
  p1.setAttribute('d', 'M4 2.5h5.5L12.5 5.5v8h-8.5z');
  const p2 = document.createElementNS(ns, 'path');
  p2.setAttribute('d', 'M9.5 2.5v3h3');
  svg.append(p1, p2);
  return svg;
}

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text != null) n.textContent = text;
  return n;
}

const hasNonASCII = (s) => /[^\x00-\x7F]/.test(s);

function scoreSearchMatch(item, q, tokens) {
  if (item.e === q) return 2000;
  for (const tok of tokens) {
    if (!item.search.includes(tok) && item.e !== tok) return -1;
  }
  const n = item.nameLower;
  let score = (6 - item.catOrder) * 18; // Strong priority for Objects (0) & Places (1)
  if (n === q) score += 120;
  else if (n.startsWith(q)) score += 70;
  else if (tokens.every((t) => n.includes(t))) score += 40;
  else if (tokens.some((t) => new RegExp(`\\b${t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`).test(item.search))) score += 20;
  return score;
}

let state = null;
let globalBound = false;

function setOpen(open, restoreFocus = false) {
  if (!state) return;
  const { btn, pop } = state;
  pop.hidden = !open;
  btn.setAttribute('aria-expanded', String(open));
  if (open) {
    pop.style.left = '';
    pop.style.right = '';
    requestAnimationFrame(() => {
      if (pop.hidden) return;
      const r = pop.getBoundingClientRect();
      if (r.right > window.innerWidth - 12) {
        pop.style.left = 'auto';
        pop.style.right = '0';
      } else if (r.left < 12) {
        pop.style.left = `${12 - r.left}px`;
      }
      state.searchInput?.focus();
    });
  } else if (restoreFocus) {
    btn.focus();
  }
}

function updatePreview(item, fallbackGlyph) {
  if (!state) return;
  const { previewIcon, previewLabel, previewCat } = state;
  if (item) {
    previewIcon.textContent = item.e;
    previewLabel.textContent = item.name;
    previewCat.textContent = item.catLabel;
    return;
  }
  const known = fallbackGlyph ? emojiByGlyph.get(fallbackGlyph) : null;
  if (known) {
    previewIcon.textContent = known.e;
    previewLabel.textContent = known.name;
    previewCat.textContent = 'Current icon';
    return;
  }
  previewIcon.textContent = fallbackGlyph || '🗂️';
  previewLabel.textContent = fallbackGlyph ? 'Current icon' : 'Pick an icon (Objects & Places first)';
  previewCat.textContent = '';
}

function currentButtonGlyph(btn) {
  return (btn?.querySelector('span')?.textContent || '').trim();
}

function renderGridSection(container, title, items, activeGlyph, secKey = 'sec') {
  if (!items.length) return;
  const heading = el('div', 'emoji-section-label', title);
  heading.id = `emoji-sec-${secKey}`;
  const grid = el('div', 'emoji-grid');
  grid.setAttribute('role', 'group');
  grid.setAttribute('aria-labelledby', heading.id);
  for (const item of items) {
    const b = el('button', `emoji-cell${item.e === activeGlyph ? ' is-active' : ''}`, item.e);
    b.type = 'button';
    b.dataset.pickIcon = item.e;
    b.title = item.name;
    b.setAttribute('aria-label', `${item.e} ${item.name} (${item.catLabel})`);
    grid.append(b);
  }
  container.append(heading, grid);
}

function renderBody() {
  if (!state) return;
  const { body, searchInput, tabsWrap, clearBtn, btn, activeCat } = state;
  const cats = getCatalog();
  const activeGlyph = currentButtonGlyph(btn);
  const rawQuery = (searchInput.value || '').trim();
  const q = rawQuery.toLowerCase();

  if (clearBtn) clearBtn.disabled = !activeGlyph;

  let activeTabEl = null;
  for (const tabBtn of tabsWrap.querySelectorAll('[data-emoji-cat]')) {
    const sel = !q && tabBtn.dataset.emojiCat === activeCat;
    tabBtn.classList.toggle('is-active', sel);
    tabBtn.setAttribute('aria-selected', String(sel));
    if (sel) activeTabEl = tabBtn;
  }
  if (q) {
    body.removeAttribute('aria-labelledby');
    body.setAttribute('aria-label', 'Icon search results');
  } else if (activeTabEl?.id) {
    body.removeAttribute('aria-label');
    body.setAttribute('aria-labelledby', activeTabEl.id);
  }

  body.replaceChildren();

  if (q) {
    const tokens = q.split(/\s+/).filter(Boolean);
    const hits = [];
    for (const cat of cats) {
      for (const item of cat.items) {
        const sc = scoreSearchMatch(item, q, tokens);
        if (sc >= 0) hits.push({ item, sc });
      }
    }
    hits.sort((a, b) => (b.sc - a.sc) || (a.item.catOrder - b.item.catOrder));
    const sliced = hits.slice(0, 120).map((h) => h.item);

    if (hasNonASCII(rawQuery) && Array.from(rawQuery).length <= 16 && !(sliced.length === 1 && sliced[0].e === rawQuery)) {
      const pasteBtn = el('button', 'emoji-paste-btn');
      pasteBtn.type = 'button';
      pasteBtn.dataset.pickIcon = rawQuery;
      pasteBtn.append(el('span', 'emoji-paste-glyph', rawQuery), el('span', 'emoji-paste-text', `Use pasted icon "${rawQuery}"`));
      body.append(pasteBtn);
    }

    if (sliced.length) {
      renderGridSection(body, `${hits.length} match${hits.length === 1 ? '' : 'es'}`, sliced, activeGlyph, 'search');
    } else if (!hasNonASCII(rawQuery)) {
      body.append(el('div', 'emoji-empty', `No icons matching "${rawQuery}". Try pasting any emoji directly.`));
    }
    updatePreview(sliced[0] || null, activeGlyph);
    return;
  }

  if (activeCat === DEFAULT_CAT) {
    const recents = readRecents();
    if (recents.length) {
      const recentItems = recents.map((g) => emojiByGlyph.get(g) || {
        e: g, name: 'Recent icon', catId: 'recent', catLabel: 'Recent', catOrder: -1,
      });
      renderGridSection(body, 'Recently used', recentItems, activeGlyph, 'recent');
    }
  }

  const cat = cats.find((c) => c.id === activeCat) || cats[0];
  renderGridSection(body, cat.label, cat.items, activeGlyph, cat.id);
  body.scrollTop = 0;
  updatePreview(null, activeGlyph);
}

function applyIcon(icon) {
  if (!state) return;
  const { btn, bootstrap, pg, pageSel, patch, showToast, fail } = state;
  const pid = bootstrap?.page_id;
  setOpen(false);
  if (!pid) return;
  const cleaned = (icon || '').trim();
  patch(pg(pid), { icon: cleaned }).then(() => {
    if (cleaned) {
      btn.replaceChildren(el('span', null, cleaned));
      pushRecent(cleaned);
    } else {
      btn.replaceChildren(makeButtonDefaultSVG());
    }
    const sel = `#sidebar [data-row-page-id="${CSS.escape(pid)}"] .nav-icon, #nav-favorites ${pageSel(pid)} .nav-icon`;
    document.querySelectorAll(sel).forEach((slot) => {
      if (cleaned) slot.textContent = cleaned;
      else slot.replaceChildren(makeSidebarDefaultSVG());
    });
    showToast?.(cleaned ? 'Icon updated' : 'Icon cleared');
  }).catch((err) => fail?.(err, 'Unable to update page icon'));
}

function handleGridArrowKey(e, activeEl) {
  const cells = [...state.body.querySelectorAll('button[data-pick-icon]')];
  if (!cells.length) return false;
  const idx = cells.indexOf(activeEl);
  const cols = 8;
  let nextIdx = -1;
  switch (e.key) {
    case 'ArrowRight':
      nextIdx = idx < 0 ? 0 : Math.min(cells.length - 1, idx + 1);
      break;
    case 'ArrowLeft':
      nextIdx = idx <= 0 ? 0 : idx - 1;
      break;
    case 'ArrowDown':
      nextIdx = idx < 0 ? 0 : Math.min(cells.length - 1, idx + cols);
      break;
    case 'ArrowUp':
      if (idx >= 0 && idx < cols) {
        state.searchInput?.focus();
        return true;
      }
      if (idx >= cols) nextIdx = idx - cols;
      break;
    default:
      return false;
  }
  if (nextIdx >= 0 && cells[nextIdx]) {
    e.preventDefault();
    cells[nextIdx].focus();
    return true;
  }
  return false;
}

function buildPickerDOM(pop) {
  const cats = getCatalog();
  pop.replaceChildren();

  const header = el('div', 'emoji-header');
  const searchInput = el('input', 'emoji-search');
  searchInput.type = 'search';
  searchInput.placeholder = 'Search objects, places, icons…';
  searchInput.setAttribute('aria-label', 'Search page icons');
  searchInput.autocomplete = 'off';
  searchInput.spellcheck = false;

  const popPrefix = pop.id || 'emoji-picker';
  const panelId = `${popPrefix}-panel`;

  const randBtn = el('button', 'emoji-action', '🎲');
  randBtn.type = 'button';
  randBtn.title = 'Random object or place icon';
  randBtn.setAttribute('aria-label', '🎲 Pick random object or place icon');

  const clearBtn = el('button', 'emoji-action emoji-clear', 'Clear');
  clearBtn.type = 'button';
  clearBtn.title = 'Remove page icon';

  header.append(searchInput, randBtn, clearBtn);

  const tabsWrap = el('div', 'emoji-tabs');
  tabsWrap.setAttribute('role', 'tablist');
  tabsWrap.setAttribute('aria-label', 'Icon categories');
  for (const cat of cats) {
    const tab = el('button', 'emoji-tab', cat.icon);
    tab.type = 'button';
    tab.setAttribute('role', 'tab');
    tab.id = `${popPrefix}-tab-${cat.id}`;
    tab.setAttribute('aria-controls', panelId);
    tab.dataset.emojiCat = cat.id;
    tab.title = cat.label;
    tab.setAttribute('aria-label', `${cat.icon} ${cat.label}`);
    tabsWrap.append(tab);
  }

  const body = el('div', 'emoji-body');
  body.id = panelId;
  body.setAttribute('role', 'tabpanel');
  body.setAttribute('aria-labelledby', `${popPrefix}-tab-${DEFAULT_CAT}`);

  const footer = el('div', 'emoji-footer');
  const previewIcon = el('span', 'emoji-preview-glyph', '🗂️');
  const previewMeta = el('div', 'emoji-preview-meta');
  const previewLabel = el('span', 'emoji-preview-name', '');
  const previewCat = el('span', 'emoji-preview-cat', '');
  previewMeta.append(previewLabel, previewCat);
  footer.append(previewIcon, previewMeta);

  pop.append(header, tabsWrap, body, footer);

  state.searchInput = searchInput;
  state.clearBtn = clearBtn;
  state.tabsWrap = tabsWrap;
  state.body = body;
  state.previewIcon = previewIcon;
  state.previewLabel = previewLabel;
  state.previewCat = previewCat;

  searchInput.addEventListener('input', () => renderBody());
  searchInput.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') {
      const first = body.querySelector('button[data-pick-icon]');
      if (first) {
        e.preventDefault();
        first.focus();
      }
    } else if (e.key === 'Enter') {
      const first = body.querySelector('button[data-pick-icon]');
      if (first) {
        e.preventDefault();
        applyIcon(first.dataset.pickIcon || '');
      }
    }
  });

  tabsWrap.addEventListener('click', (e) => {
    const tab = e.target.closest('[data-emoji-cat]');
    if (!tab || !state) return;
    state.activeCat = tab.dataset.emojiCat || DEFAULT_CAT;
    searchInput.value = '';
    renderBody();
  });

  tabsWrap.addEventListener('keydown', (e) => {
    const tabBtns = [...tabsWrap.querySelectorAll('[role="tab"]')];
    const idx = tabBtns.indexOf(document.activeElement);
    if (idx < 0 || !state) return;
    let next = -1;
    if (e.key === 'ArrowRight') next = (idx + 1) % tabBtns.length;
    else if (e.key === 'ArrowLeft') next = (idx - 1 + tabBtns.length) % tabBtns.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = tabBtns.length - 1;
    if (next >= 0) {
      e.preventDefault();
      const target = tabBtns[next];
      target.focus();
      state.activeCat = target.dataset.emojiCat || DEFAULT_CAT;
      searchInput.value = '';
      renderBody();
    }
  });

  randBtn.addEventListener('click', () => {
    const pool = cats.slice(0, 4).flatMap((c) => c.items); // Objects, Places, Nature, Symbols
    if (!pool.length) return;
    const pick = pool[Math.floor(Math.random() * pool.length)];
    applyIcon(pick.e);
  });

  clearBtn.addEventListener('click', () => applyIcon(''));

  const showCellPreview = (e) => {
    const cell = e.target.closest('button[data-pick-icon]');
    if (!cell) return;
    const glyph = cell.dataset.pickIcon || '';
    updatePreview(emojiByGlyph.get(glyph) || (glyph ? { e: glyph, name: 'Custom emoji', catLabel: 'Pasted' } : null), currentButtonGlyph(state.btn));
  };
  body.addEventListener('mouseover', showCellPreview);
  body.addEventListener('focusin', showCellPreview);

  body.addEventListener('click', (e) => {
    const cell = e.target.closest('button[data-pick-icon]');
    if (!cell) return;
    applyIcon(cell.dataset.pickIcon || '');
  });

  pop.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false, true);
      return;
    }
    if (document.activeElement && state.body.contains(document.activeElement)) {
      handleGridArrowKey(e, document.activeElement);
    }
  });
}

function ensureGlobalListeners() {
  if (globalBound) return;
  globalBound = true;
  document.addEventListener('click', (e) => {
    if (!state || state.pop.hidden) return;
    if (state.pop.contains(e.target) || state.btn.contains(e.target)) return;
    setOpen(false);
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && state && !state.pop.hidden) {
      e.preventDefault();
      setOpen(false, true);
    }
  });
}

export default {
  togglePicker(opts) {
    const { btn, pop } = opts || {};
    if (!btn || !pop) return;
    const sameTarget = state && state.pop === pop;
    if (sameTarget && !pop.hidden) {
      setOpen(false);
      return;
    }
    const needBuild = !sameTarget || pop.dataset.emojiReady !== '1';
    state = {
      ...(state || {}),
      ...opts,
      activeCat: DEFAULT_CAT,
    };
    ensureGlobalListeners();
    if (needBuild) {
      pop.dataset.emojiReady = '1';
      buildPickerDOM(pop);
    } else if (state.searchInput) {
      state.searchInput.value = '';
    }
    renderBody();
    setOpen(true);
  },
};
